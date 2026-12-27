// `maintenance upgrade` 的 33 步骤注册表（升级兼容与迁移账本设计 §8/§10）。
// 每个步骤的 Apply 复用既有一次性命令的内部函数（单一实现），stdout/stderr
// 经 CaptureOutput 捕获后进 detail_json；Check 与 Verify 同源（本文件每个
// 步骤的 check 闭包同时作为 Satisfied 与 Verify 的实现）。
//
// revision 1..13 的分配即设计 §10 表序（revision 7 chat-account-only-binding
// 已随 AI 问答退役删除，序列 6 后直接 8；已执行库的账本行只记历史事实，
// 不受注册表删步影响）；golden 测试钉死
// (revision, step_id, implVersion) 有序对。低序步骤不得依赖高序产物（§8.4-3）。
// revision 13（account-schedulable-normalization，T91-3 / B1-10）是纯数据
// 归一：active 账户的派生 schedulable 收敛为 1。revision 20
// （retire-cross-protocol-entry-mappings，PLAN-20261106T162344524Z 批次C）是
// 跨协议入口映射退役：一个 Destructive 步骤按序执行归一→删除→删 schema 三个
// 阶段（账本 revision 主键 + 注册表唯一校验决定一个 revision 只能注册一个
// 步骤，阶段 ID 与逐阶段计数进 detail_json / stderr / dry-run 输出）。revision
// 22（retire-high-concurrency-groups，普通分组可选调度策略设计 §5）是
// high_concurrency 分组退役：一个 Destructive 步骤把 groups /
// group_authorization_settings 迁为 personal + 两键策略并按首成员重算超级分组
// 自身行，needs_review 行阻断（与 migrate-group-policy CLI 共用迁移内核）。
// revision 30（capability-domain-declaration-retirement，AI账户上游接口能力
// 设计 §3）是五域上游接口能力声明退役：无 DDL 纯数据步骤（RequiredBeforeStartup），
// 删除五域账户（含软删除行，凭据键与连接行对 deleted_at 对称）凭据中的
// supported_endpoint_modes 键与 account_endpoint_modes 五域连接行（清洗内核
// 在 internal/capabilitydomain）。revision 31（authz-claim-simplification，
// 2026-11-22 授权治理模型大简化裁决）是授权治理审批/冷却/快照/复核机制退役：
// revision 28/29/30 未上生产仅 dev、无兼容包袱，当前 schema 已不再定义四张
// 退役表与退役列（未发布 revision 直接删语句），存量 dev 库由本步骤在单事务
// 内 DROP 并把 grants/sources/runtime 三个 status 词表收敛为 7 值。revision
// 32（team-member-history-retirement，2026-11-22 团队不记录历史成员裁决）是
// 授权团队历史成员退役：DELETE 历史成员行 + 成员表支撑两列 DROP + 索引族
// 重建。revision 33（authz-return-retirement，2026-11-23 归还退役裁决）是
// 授权归还退役：三表存量 returned 归并 paused、sources 归还时间/归还人两列
// DROP、status 词表原位收敛为 6 值。revision 38（account-schema-final-
// convergence，2026-11-28 收口批）是目标 schema 最后一批收敛：accounts.type
// 重命名 account_type、protocol 两列与 protocols/protocol_endpoint_families
// 两旧表退役、fresh DDL 同文刷新可用性 dirty 触发器。revision 39
// （account-type-dimension-retirement，2026-11-30 OAuth 账户退场裁决）是账户
// 类型维度整体退役：删除非 API Key 测试任务与 OAuth 快照/设置残留、清空两张
// 可用性投影缓存、DROP accounts 四列与 account_test_tasks/投影表的类型列、
// DROP 两枚类型查找索引并重建四条去掉类型谓词的部分索引、收窄
// account_usage_snapshots.kind CHECK，并在同事务把可用性 dirty 触发器函数
// 替换为 rev39 最终文本。revision 40（account-protocol-face，2026-11-30 账户
// 协议面选择改造）是纯加法 DDL：accounts.protocol_face 可空列 + 四面 CHECK
// （NULL = 不锁定/全部面），不迁数据、不回填，可在线执行。revision 41
// （account-single-protocol，2026-12-01 账户协议单选裁决）把 protocol_face
// 全表必填做彻底：单事务回填 protocol_face（chat 行取已声明 mode 支持的首个
// 声明协议、五域行落域名、授权实例继承来源）、清洗 chat 行词表外 mode 并补齐
// 测试协议面能力集、越界凭据影子改写、检查形态回落并 SET NOT NULL（九值具名
// CHECK 重建为 fresh 同文同名）。2026-12-02 revision 42 多协议支持后，本步骤
// 不再收窄账户的多协议面 mode（见步骤注释）。revision 45
// （accounts-vendor-code-drop，2026-12-08 账户列表模型系列筛选与 vendor_code
// 退役裁决）是账户供应商维度退场收口：单事务 DROP CHECK
// accounts_vendor_driver_consistency_check、DROP accounts.vendor_code（FK 随列
// 删），并把可用性 dirty 触发器组刷新为无 vendor_code 引用的 rev45 文本。
// revision 49（model-check-composite-single-profile，2026-12-17 模型检测综合
// 计分与单档检测设计 §5.2，2026-12-17/18 用户裁决）是模型检测档位与超时处罚
// 开关退役收口：单事务 DROP 8 列——juhe_business 三表 model_quality_policies /
// model_quality_schedules 的 profile 与 timeout_penalty_enabled、
// account_quality_enforcements.profile、juhe_j3b 两表
// account_quality_health_hourly.profile 与 model_check_runs 的
// trusted_comparison_enabled / trusted_comparison_available（内联列 CHECK 随列
// 删）；model_check_runs.profile 保留作历史判别列（新运行写 'standard'）。
// 无数据迁移（历史 JSON 原样保留）；DROP 不可回滚，执行前必须完成可恢复备份。
// revision 52（proxy-pool-health-retirement，2026-12-19 独立池健康探测退役
// 裁决）是独立池健康探测退役收口：单事务先重装 fresh 单源文本
// proxy-pool-dirty-triggers（触发器改 AFTER UPDATE OF name, type, enabled,
// test_status，函数在 ROW(name,type,enabled) 变化或 OLD/NEW test_status 的
// failed 布尔跃迁时按 proxy_pool_members 关联账户标脏），随后 DROP
// idx_proxy_profiles_pool_health_due 与 proxy_profiles 三条池健康投影列；
// Preflight 只读统计 failed 档案/涉及池数与全成员不可分配启用池及其绑定账户
// 数（统计不阻断、查询错误 fail-closed）。DROP 不可回滚，执行前必须完成
// 定向/全量备份。
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/accountconnector"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/accountsingleprotocol"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/authzgovernance"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/capabilitydomain"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/directproxymigration"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/groupspolicymigration"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/keyipmigration"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/modelhealthhourly"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/modelhealthstate"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/poolhealthretirement"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/qualityscheduletieredinterval"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/qualitytargets"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/upgradepipeline"
)

// upgradeTargets 解析三个辅助 target 的连接串（env 优先，缺失回落 primary）。
// upgradeTargets 的所有域共用同一个 --dsn：J3a/J3b/J2 表与主库同实例，
// 不再支持维护专用的独立连接串（账号/密码差异由 PG 角色或 URL query 表达）。
func upgradeTargets(primaryDSN string) (j3a, j3b, balance string) {
	return primaryDSN, primaryDSN, primaryDSN
}

// openPG 打开 PG 连接（pgx stdlib 驱动在包内注册一次）。
func openPG(dsn string) (*sql.DB, error) {
	return sql.Open("pgx", dsn)
}

// callResult 捕获既有 *Result 函数的输出并返回退出码（0=成功）。
func callResult(fn func() int) (code int, output string) {
	stdoutText, stderrText := upgradepipeline.CaptureOutput(func() {
		code = fn()
	})
	return code, stdoutText + stderrText
}

// exitErr 把步骤内命令退出码转成错误（detail 携带捕获输出）。
func exitErr(stepID, output string, code int) error {
	tail := output
	if len(tail) > 4000 {
		tail = tail[len(tail)-4000:]
	}
	return fmt.Errorf("%s 命令退出码 %d；输出尾部: %s", stepID, code, tail)
}

// upgradeManifestTempPath 为 runner 直连迁移生成 manifest 落盘路径：直连迁移
// CLI（merge-super-groups / upstream-base-url-version-root）自 2026-12-06 起强制
// --manifest-out（apply 后归档供复核），runner 不再交互确认，按步骤 ID + 时间戳
// 落系统临时目录。
func upgradeManifestTempPath(stepID string) string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("juhe-ai-upgrade-%s-%d.json", stepID, time.Now().UnixNano()))
}

// isUndefinedRelationOrSchema 判定 PG 42P01（表/关系不存在）与 3F000
// （schema 不存在）。fresh 空库在 EnsurePostgres 之前查询
// `juhe_business.<table>` 会得到 3F000，与表缺失同义，必须按 0 行处理，
// 否则 upgrade 会在建表前失败。
func isUndefinedRelationOrSchema(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000")
}

// sqlScalar 执行单值查询。fresh 库语义（§9.4-6 先于 EnsurePostgres 求值）：
// 关系或 schema 不存在（42P01/3F000）按 0 行处理——「表/列尚未建立」即
// 「无可迁移数据」，谓词据此返回未满足或空跑；结构由后续 EnsureAll 保证收敛。
func sqlScalar(ctx context.Context, dsn, query string, args ...any) (int, error) {
	db, err := openPG(dsn)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var value int
	if err := db.QueryRowContext(ctx, query, args...).Scan(&value); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		if isUndefinedRelationOrSchema(err) {
			return 0, nil
		}
		return 0, err
	}
	return value, nil
}

// sqlExecCount 执行幂等写语句并返回受影响行数（关系/schema 不存在按 0 行，
// 与 sqlScalar 的 fresh 库语义一致）。
func sqlExecCount(ctx context.Context, dsn, statement string) (int, error) {
	db, err := openPG(dsn)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	result, err := db.ExecContext(ctx, statement)
	if err != nil {
		if isUndefinedRelationOrSchema(err) {
			return 0, nil
		}
		return 0, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(affected), nil
}

// T91-3（R7-B B1-10 裁决）存量归一：schedulable 改为账户状态派生后，
// status='active' 的行必须可调度。只命中「active 且 schedulable=0」这一组合
// （历史手工关闭调度 / 旧版本 PATCH 传 false 的残留），不写 config_revision
// 与 updated_at——这不是用户配置变更，只是把存量收敛到派生值；语句幂等，
// 完成态零写入。
const (
	schedulableNormalizationPendingSQL = `SELECT count(*) FROM juhe_business.accounts
		WHERE status = 'active' AND schedulable = 0`
	schedulableNormalizationUpdateSQL = `UPDATE juhe_business.accounts SET schedulable = 1
		WHERE status = 'active' AND schedulable = 0`
)

// tableExists / columnExists 是 Check 谓词的结构探测原语。
func tableExists(ctx context.Context, dsn, schemaName, table string) (bool, error) {
	value, err := sqlScalar(ctx, dsn,
		`SELECT count(*) FROM information_schema.tables WHERE table_schema = $1 AND table_name = $2`,
		schemaName, table)
	return value > 0, err
}

func columnExists(ctx context.Context, dsn, schemaName, table, column string) (bool, error) {
	value, err := sqlScalar(ctx, dsn,
		`SELECT count(*) FROM information_schema.columns WHERE table_schema = $1 AND table_name = $2 AND column_name = $3`,
		schemaName, table, column)
	return value > 0, err
}

// ---------- revision 20：跨协议入口映射退役与 codex context schema 清退 ----------
//
// PLAN-20261106T162344524Z 批次C（2026-11-07 用户裁决：不支持跨协议模型映射，
// 强制客户端协议与上游协议一致）。一个 Destructive 步骤在 contract/all 相按序
// 执行三个阶段；每阶段独立幂等、中断重跑安全（阶段 0/1 按库内现值收敛，阶段
// 2 是 IF EXISTS 空操作安全）：
//  0. normalize-legacy-entry-mapping-families：两侧按反向别名表归一历史
//     token（anthropic_messages→messages、gemini_generate_content→
//     generate_content、gemini_stream_generate→stream_generate_content）。
//     归一前先处理 (account_id, source_model, source_endpoint_family) 唯一键
//     冲突：canonical 行（现行词表 token）已存在时删除 legacy 重复行
//     （canonical 优先），禁止 UPDATE 撞唯一键；Gemini legacy pair
//     （gemini_stream_generate → gemini_generate_content）归一后即现行写侧
//     合法 pair（协议等价，保留），报告中单列保留数；未知 token 不改写，计数
//     进 dry-run/detail 报告。
//  1. retire-cross-protocol-entry-mappings：删除规范化后仍非合规的行——
//     normalized(source) <> normalized(target) 且非 normalized(source) =
//     'stream_generate_content' AND normalized(target) = 'generate_content'
//     （normalized() 以显式 CASE 表达，不依赖运行时词表隐式转换）。
//  2. retire-codex-context-schema：DROP SCHEMA IF EXISTS juhe_codex_context
//     CASCADE（4 表 9 索引；磁盘历史 codex-context/ 目录由部署文档要求人工
//     备份后清理，不在本步骤范围）。

// entryMappingLegacyFamilyTokenList 是反向别名表的键（现行写侧词表之外的
// 历史 family token）；entryMappingCurrentFamilyTokenList 是现行 7 协议词表。
// 两者均为包内常量，仅供 SQL 文本拼接，无注入面。
const entryMappingLegacyFamilyTokenList = `'anthropic_messages','gemini_generate_content','gemini_stream_generate'`

const entryMappingCurrentFamilyTokenList = `'chat_completions','responses','messages','generate_content','stream_generate_content','video_generation','tts'`

// entryMappingFamilyNormalizeExpr 生成单列的显式 CASE 归一投影（计划裁决：
// normalized() 必须显式表达）。column 为包内拼装的固定列名/别名。
func entryMappingFamilyNormalizeExpr(column string) string {
	return `CASE ` + column + `
				 WHEN 'anthropic_messages' THEN 'messages'
				 WHEN 'gemini_generate_content' THEN 'generate_content'
				 WHEN 'gemini_stream_generate' THEN 'stream_generate_content'
				 ELSE ` + column + ` END`
}

// entryMappingConflictPredicate 是「legacy 源族行与既有 canonical 行在
// (account_id, source_model, 归一后源族) 上冲突」的 EXISTS 片段。调用方必须
// 已把外层行限定为 source_endpoint_family ∈ 历史 token（canonical 行的自匹配
// 不可能：CASE(legacy) ≠ legacy）。outerRef 为外层行的列限定前缀。
func entryMappingConflictPredicate(outerRef string) string {
	return `EXISTS (
					SELECT 1 FROM juhe_business.account_entry_mappings canonical
					 WHERE canonical.account_id = ` + outerRef + `account_id
					   AND canonical.source_model = ` + outerRef + `source_model
					   AND canonical.source_endpoint_family = ` + entryMappingFamilyNormalizeExpr(outerRef+`source_endpoint_family`) + `)`
}

// entryMappingRetirePredicate 是阶段 1 的删除谓词：归一后仍非合规（跨族且非
// Gemini stream 归一 pair）。Satisfied / Apply / Verify 共用本片段（同源）。
func entryMappingRetirePredicate() string {
	source := entryMappingFamilyNormalizeExpr(`source_endpoint_family`)
	target := entryMappingFamilyNormalizeExpr(`target_endpoint_family`)
	return source + ` <> ` + target + `
				 AND NOT (` + source + ` = 'stream_generate_content'
				          AND ` + target + ` = 'generate_content')`
}

// entryMigrationCounters 是三阶段的只读计数投影（dry-run / Apply 预检共用；
// 计数语义模拟「阶段 0 → 1 → 2」执行后的库态：冲突行计入删除、归一计数排除
// 冲突行、阶段 1 计数按归一投影求值）。
type entryMigrationCounters struct {
	LegacyTokenRows      int            // 两侧仍带历史 token 的行数（阶段 0 完成态谓词）
	ConflictsByAlias     map[string]int // 唯一键冲突待删（按历史别名）
	ConflictRows         int
	NormalizedSource     map[string]int // 待归一 source 侧（按历史别名，排除冲突行）
	NormalizedTarget     map[string]int // 待归一 target 侧（按历史别名）
	PendingUpdateRows    int            // 阶段 0 预计 UPDATE 行数
	GeminiLegacyPairKept int            // gemini_stream_generate → gemini_generate_content 归一后保留数
	UnknownTokens        map[string]int // 归一后仍不在现行词表的 token（不改写，只报告）
	NonCompliantRows     int            // 阶段 1 待删行数（完成态谓词）
	NonCompliantByPair   map[string]int // 阶段 1 待删行按「归一 source->target」分布
	CodexSchemaExists    bool           // 阶段 2 完成态谓词
	CodexSchemaTables    int
	CodexSchemaIndexes   int
}

func newEntryMigrationCounters() *entryMigrationCounters {
	return &entryMigrationCounters{
		ConflictsByAlias:   map[string]int{},
		NormalizedSource:   map[string]int{},
		NormalizedTarget:   map[string]int{},
		UnknownTokens:      map[string]int{},
		NonCompliantByPair: map[string]int{},
	}
}

// sqlCountByKey 执行 (key text, n integer) 两列查询并聚合为 map（关系/schema
// 不存在按空集处理，与 sqlScalar 的 fresh 库语义一致）。
func sqlCountByKey(ctx context.Context, dsn, query string, args ...any) (map[string]int, error) {
	db, err := openPG(dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		if isUndefinedRelationOrSchema(err) {
			return map[string]int{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var key string
		var count int
		if err := rows.Scan(&key, &count); err != nil {
			return nil, err
		}
		out[key] = count
	}
	return out, rows.Err()
}

// countEntryMigrationState 只读求值三阶段计数。查询形状模拟执行顺序：
// 冲突行计入删除计数；归一/保留/未知 token/阶段 1 计数都排除冲突删除行
// （NOT (source ∈ legacy AND 冲突)），未知 token 再排除阶段 1 将删除的行，
// 使 dry-run 计数与 Apply 实际值同形状。
func countEntryMigrationState(ctx context.Context, dsn string) (*entryMigrationCounters, error) {
	counters := newEntryMigrationCounters()

	// 行级存活谓词：不被阶段 0a 冲突删除，且不会命中阶段 1 删除谓词。
	surviving := ` NOT (source_endpoint_family IN (` + entryMappingLegacyFamilyTokenList + `)
		   AND ` + entryMappingConflictPredicate(`account_entry_mappings.`) + `)
		   AND NOT (` + entryMappingRetirePredicate() + `)`

	legacySource, err := sqlCountByKey(ctx, dsn, `
		SELECT source_endpoint_family AS key, count(*) AS n
		  FROM juhe_business.account_entry_mappings
		 WHERE source_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`)
		   AND NOT `+entryMappingConflictPredicate(`account_entry_mappings.`)+`
		 GROUP BY 1`)
	if err != nil {
		return nil, fmt.Errorf("统计待归一 source 侧 family 失败: %w", err)
	}
	counters.NormalizedSource = legacySource

	legacyTarget, err := sqlCountByKey(ctx, dsn, `
		SELECT target_endpoint_family AS key, count(*) AS n
		  FROM juhe_business.account_entry_mappings
		 WHERE target_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`)
		   AND NOT (source_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`)
		   AND `+entryMappingConflictPredicate(`account_entry_mappings.`)+`)
		 GROUP BY 1`)
	if err != nil {
		return nil, fmt.Errorf("统计待归一 target 侧 family 失败: %w", err)
	}
	counters.NormalizedTarget = legacyTarget

	conflicts, err := sqlCountByKey(ctx, dsn, `
		SELECT legacy.source_endpoint_family AS key, count(*) AS n
		  FROM juhe_business.account_entry_mappings legacy
		 WHERE legacy.source_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`)
		   AND `+entryMappingConflictPredicate(`legacy.`)+`
		 GROUP BY 1`)
	if err != nil {
		return nil, fmt.Errorf("统计 family 归一唯一键冲突失败: %w", err)
	}
	counters.ConflictsByAlias = conflicts
	for _, count := range conflicts {
		counters.ConflictRows += count
	}

	// 阶段 0 预计 UPDATE 行数 = 带历史 token 且不被冲突删除的行。
	pendingUpdate, err := sqlScalar(ctx, dsn, `
		SELECT count(*) FROM juhe_business.account_entry_mappings m
		 WHERE (m.source_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`)
		    OR m.target_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`))
		   AND NOT (m.source_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`)
		   AND `+entryMappingConflictPredicate(`m.`)+`)`)
	if err != nil {
		return nil, fmt.Errorf("统计待归一行数失败: %w", err)
	}
	counters.PendingUpdateRows = pendingUpdate

	legacyTokenRows, err := sqlScalar(ctx, dsn, `
		SELECT count(*) FROM juhe_business.account_entry_mappings
		 WHERE source_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`)
		    OR target_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`)`)
	if err != nil {
		return nil, fmt.Errorf("统计历史 family token 残留失败: %w", err)
	}
	counters.LegacyTokenRows = legacyTokenRows

	geminiPairKept, err := sqlScalar(ctx, dsn, `
		SELECT count(*) FROM juhe_business.account_entry_mappings
		 WHERE source_endpoint_family = 'gemini_stream_generate'
		   AND target_endpoint_family = 'gemini_generate_content'
		   AND NOT `+entryMappingConflictPredicate(`account_entry_mappings.`))
	if err != nil {
		return nil, fmt.Errorf("统计 Gemini legacy pair 保留数失败: %w", err)
	}
	counters.GeminiLegacyPairKept = geminiPairKept

	unknownTokens, err := sqlCountByKey(ctx, dsn, `
		SELECT token, count(*) AS n FROM (
			SELECT `+entryMappingFamilyNormalizeExpr(`source_endpoint_family`)+` AS token
			  FROM juhe_business.account_entry_mappings
			 WHERE `+surviving+`
			UNION ALL
			SELECT `+entryMappingFamilyNormalizeExpr(`target_endpoint_family`)+` AS token
			  FROM juhe_business.account_entry_mappings
			 WHERE `+surviving+`
		) projected
		 WHERE token NOT IN (`+entryMappingCurrentFamilyTokenList+`)
		 GROUP BY 1`)
	if err != nil {
		return nil, fmt.Errorf("统计未知 family token 失败: %w", err)
	}
	counters.UnknownTokens = unknownTokens

	normalizedPairExpr := entryMappingFamilyNormalizeExpr(`source_endpoint_family`) + ` || '->' || ` + entryMappingFamilyNormalizeExpr(`target_endpoint_family`)
	nonCompliantByPair, err := sqlCountByKey(ctx, dsn, `
		SELECT `+normalizedPairExpr+` AS key, count(*) AS n
		  FROM juhe_business.account_entry_mappings
		 WHERE NOT (source_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`)
		   AND `+entryMappingConflictPredicate(`account_entry_mappings.`)+`)
		   AND `+entryMappingRetirePredicate()+`
		 GROUP BY 1`)
	if err != nil {
		return nil, fmt.Errorf("统计非合规映射分布失败: %w", err)
	}
	counters.NonCompliantByPair = nonCompliantByPair
	for _, count := range nonCompliantByPair {
		counters.NonCompliantRows += count
	}

	codexTables, err := sqlScalar(ctx, dsn,
		`SELECT count(*) FROM information_schema.tables WHERE table_schema = 'juhe_codex_context'`)
	if err != nil {
		return nil, fmt.Errorf("探测 juhe_codex_context 表失败: %w", err)
	}
	counters.CodexSchemaTables = codexTables
	// 索引按非主键口径计数（9 条显式 CREATE INDEX；主键约束索引不计，与计划
	// 「4 表 9 索引」口径一致）。
	codexIndexes, err := sqlScalar(ctx, dsn, `
		SELECT count(*) FROM pg_index x
		  JOIN pg_class tbl ON tbl.oid = x.indrelid
		  JOIN pg_namespace n ON n.oid = tbl.relnamespace
		 WHERE n.nspname = 'juhe_codex_context' AND NOT x.indisprimary`)
	if err != nil {
		return nil, fmt.Errorf("探测 juhe_codex_context 索引失败: %w", err)
	}
	counters.CodexSchemaIndexes = codexIndexes
	codexSchema, err := sqlScalar(ctx, dsn,
		`SELECT count(*) FROM information_schema.schemata WHERE schema_name = 'juhe_codex_context'`)
	if err != nil {
		return nil, fmt.Errorf("探测 juhe_codex_context schema 失败: %w", err)
	}
	counters.CodexSchemaExists = codexSchema > 0

	return counters, nil
}

// logPending 把待执行计数写到 w（Satisfied 求值于 dry-run 计划阶段，运维由此
// 核对各别名归一数/冲突数/删除数与 Gemini legacy pair 保留数；stdout 保持单行
// JSON 报告，计数走 stderr）。
func (c *entryMigrationCounters) logPending(w io.Writer) {
	fmt.Fprintf(w, "revision 20 normalize-legacy-entry-mapping-families：待归一 source 侧 %v / target 侧 %v；唯一键冲突待删 %d 行 %v；Gemini legacy pair（gemini_stream_generate -> gemini_generate_content）待保留 %d 行；未知 token（不改写，只报告）%v\n",
		c.NormalizedSource, c.NormalizedTarget, c.ConflictRows, c.ConflictsByAlias, c.GeminiLegacyPairKept, c.UnknownTokens)
	fmt.Fprintf(w, "revision 20 retire-cross-protocol-entry-mappings：待删除非合规映射 %d 行 %v\n",
		c.NonCompliantRows, c.NonCompliantByPair)
	if c.CodexSchemaExists {
		fmt.Fprintf(w, "revision 20 retire-codex-context-schema：juhe_codex_context 待删除（表 %d、索引 %d）\n",
			c.CodexSchemaTables, c.CodexSchemaIndexes)
	}
}

// entryMigrationRetirementSatisfied 是三阶段共享的完成态谓词（Satisfied 与
// Verify 同源）：无历史 token 残留、无非合规映射、juhe_codex_context schema
// 不存在。未知 token 不参与本谓词（按计划裁决只报告不改写）。
func entryMigrationRetirementSatisfied(ctx context.Context, dsn string) (bool, *entryMigrationCounters, error) {
	legacyTokenRows, err := sqlScalar(ctx, dsn, `
		SELECT count(*) FROM juhe_business.account_entry_mappings
		 WHERE source_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`)
		    OR target_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`)`)
	if err != nil {
		return false, nil, fmt.Errorf("统计历史 family token 残留失败: %w", err)
	}
	nonCompliantRows, err := sqlScalar(ctx, dsn, `
		SELECT count(*) FROM juhe_business.account_entry_mappings
		 WHERE `+entryMappingRetirePredicate())
	if err != nil {
		return false, nil, fmt.Errorf("统计非合规映射失败: %w", err)
	}
	codexSchema, err := sqlScalar(ctx, dsn,
		`SELECT count(*) FROM information_schema.schemata WHERE schema_name = 'juhe_codex_context'`)
	if err != nil {
		return false, nil, fmt.Errorf("探测 juhe_codex_context schema 失败: %w", err)
	}
	satisfied := legacyTokenRows == 0 && nonCompliantRows == 0 && codexSchema == 0
	if satisfied {
		return true, nil, nil
	}
	counters, err := countEntryMigrationState(ctx, dsn)
	if err != nil {
		return false, nil, err
	}
	return false, counters, nil
}

// applyEntryMigrationRetirement 按序执行三阶段并返回逐阶段 detail（进入账本
// detail_json）。写入用 RowsAffected 作权威计数，预检计数作分布明细；幂等
// 重跑在完成态上零写入。
func applyEntryMigrationRetirement(ctx context.Context, dsn string) (upgradepipeline.Detail, error) {
	counters, err := countEntryMigrationState(ctx, dsn)
	if err != nil {
		return nil, err
	}

	// 阶段 0a：唯一键冲突——canonical 优先，删除 legacy 重复行。
	deletedConflictRows, err := sqlExecCount(ctx, dsn, `
		DELETE FROM juhe_business.account_entry_mappings legacy
		 WHERE legacy.source_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`)
		   AND `+entryMappingConflictPredicate(`legacy.`))
	if err != nil {
		return nil, fmt.Errorf("删除 family 归一冲突行失败: %w", err)
	}

	// 阶段 0b：两侧全量归一（只改 family 两列，不动 updated_at——与 revision 13
	// 同款「存量收敛非用户配置变更」口径）。
	updatedRows, err := sqlExecCount(ctx, dsn, `
		UPDATE juhe_business.account_entry_mappings
		   SET source_endpoint_family = `+entryMappingFamilyNormalizeExpr(`source_endpoint_family`)+`,
		       target_endpoint_family = `+entryMappingFamilyNormalizeExpr(`target_endpoint_family`)+`
		 WHERE source_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`)
		    OR target_endpoint_family IN (`+entryMappingLegacyFamilyTokenList+`)`)
	if err != nil {
		return nil, fmt.Errorf("归一历史 family token 失败: %w", err)
	}

	// 阶段 1：删除规范化后仍非合规的映射行。
	deletedNonCompliantRows, err := sqlExecCount(ctx, dsn, `
		DELETE FROM juhe_business.account_entry_mappings
		 WHERE `+entryMappingRetirePredicate())
	if err != nil {
		return nil, fmt.Errorf("删除非合规跨协议映射失败: %w", err)
	}

	// 阶段 2：删除 juhe_codex_context schema。
	droppedSchema := false
	if counters.CodexSchemaExists {
		if _, err := sqlExecCount(ctx, dsn, `DROP SCHEMA IF EXISTS juhe_codex_context CASCADE`); err != nil {
			return nil, fmt.Errorf("删除 juhe_codex_context schema 失败: %w", err)
		}
		droppedSchema = true
	}

	fmt.Fprintf(os.Stderr, "revision 20 归一：唯一键冲突删除 %d 行（预检 %d），family 归一 %d 行（预检 %d）\n",
		deletedConflictRows, counters.ConflictRows, updatedRows, counters.PendingUpdateRows)
	fmt.Fprintf(os.Stderr, "revision 20 非合规映射删除：%d 行（预检 %d）\n", deletedNonCompliantRows, counters.NonCompliantRows)
	fmt.Fprintf(os.Stderr, "revision 20 juhe_codex_context schema 清退：%v（表 %d、索引 %d）\n",
		droppedSchema, counters.CodexSchemaTables, counters.CodexSchemaIndexes)

	return upgradepipeline.Detail{
		"normalize-legacy-entry-mapping-families": map[string]any{
			"conflictsByAlias":        counters.ConflictsByAlias,
			"deletedConflictRows":     deletedConflictRows,
			"normalizedSourceByAlias": counters.NormalizedSource,
			"normalizedTargetByAlias": counters.NormalizedTarget,
			"updatedRows":             updatedRows,
			"geminiLegacyPairKept":    counters.GeminiLegacyPairKept,
			"unknownTokens":           counters.UnknownTokens,
		},
		"retire-cross-protocol-entry-mappings": map[string]any{
			"deletedRows": deletedNonCompliantRows,
			"byPair":      counters.NonCompliantByPair,
		},
		"retire-codex-context-schema": map[string]any{
			"schemaExistsBefore": counters.CodexSchemaExists,
			"tables":             counters.CodexSchemaTables,
			"indexes":            counters.CodexSchemaIndexes,
			"dropped":            droppedSchema,
		},
	}, nil
}

// verifyEntryMigrationRetirement 是 Apply 后的完成态核验（与
// entryMigrationRetirementSatisfied 同一谓词，逐阶段给出可归因错误）。
func verifyEntryMigrationRetirement(ctx context.Context, dsn string) error {
	satisfied, counters, err := entryMigrationRetirementSatisfied(ctx, dsn)
	if err != nil {
		return err
	}
	if satisfied {
		return nil
	}
	if counters == nil {
		return errors.New("revision 20 完成态谓词未满足但无计数明细")
	}
	if counters.LegacyTokenRows > 0 {
		return fmt.Errorf("revision 20 归一未完成：仍有 %d 行历史 family token（source %v / target %v）",
			counters.LegacyTokenRows, counters.NormalizedSource, counters.NormalizedTarget)
	}
	if counters.NonCompliantRows > 0 {
		return fmt.Errorf("revision 20 仍存在 %d 条非合规跨协议映射 %v", counters.NonCompliantRows, counters.NonCompliantByPair)
	}
	if counters.CodexSchemaExists {
		return fmt.Errorf("revision 20 juhe_codex_context schema 仍存在（表 %d、索引 %d）",
			counters.CodexSchemaTables, counters.CodexSchemaIndexes)
	}
	return errors.New("revision 20 完成态谓词未满足")
}

// ---------- revision 22：high_concurrency 分组迁移为 personal + 两键策略 ----------
//
// 普通分组可选调度策略设计 §5（2026-11-09 裁决）：退役 high_concurrency 分组
// 类型，把 defaultSoftConcurrency / clientIpConcurrencyLimit 两个可选策略并入
// 普通分组。一个 Destructive 步骤在停写窗口内：
//  1. groups 全部行迁为 personal，16 键旧策略按执行时 globalMax 映射为两键
//     （globalMax 取 JUHE_AI_CONCURRENCY_GLOBAL_MAX 实际值，缺失/非法回落默认
//     5000；阈值 ∈ [1, min(1000000, globalMax)) 保留，缺失/<=0/>=globalMax →
//     -1；IP 限制保留；两项都默认 → NULL）；
//  2. group_authorization_settings 的 group_type/策略列清为 personal/NULL
//    （覆盖退役，契约 §2.1）；
//  3. 超级分组自身行按首成员重算（保持成员策略指纹一致，契约 §4）。
//
// 畸形 JSON/未知键/未知 group_type 行进入 needs_review 并阻断 apply（CLI 退出
// 码 3；upgrade 步骤 Apply 返回错误停账本于 running），不静默修复（契约 §8-14）。
// 不更新 updated_at（§8-13，由发布流程重启进程刷新运行时缓存）。与一次性命令
// migrate-group-policy 共用同一迁移内核（Satisfied/Verify 与内核完成态谓词
// 同源；dry-run 由 CLI 的 --dry-run/--check=preflight 承载，升级前先跑 CLI
// 盘点并复核 manifest）。

// groupPolicySatisfied 是 revision 22 的完成态谓词（Satisfied 与 Verify 同源）：
// 两表无 personal 之外的 group_type、策略列只含两键或 NULL。fresh 库语义
// （§9.4-6）：groups 表尚未建立即「无可迁移数据」，谓词返回满足。
func groupPolicySatisfied(ctx context.Context, dsn string) (bool, error) {
	exists, err := tableExists(ctx, dsn, "juhe_business", "groups")
	if err != nil {
		return false, err
	}
	if !exists {
		return true, nil
	}
	db, err := openPG(dsn)
	if err != nil {
		return false, err
	}
	defer db.Close()
	return groupspolicymigration.Satisfied(ctx, db)
}

// groupPolicyGlobalMaxFromEnv 读取旧二进制运行时的实际 globalMax
// （JUHE_AI_CONCURRENCY_GLOBAL_MAX，契约 §5.2：阈值保留区间按执行时的实际值
// 判定）。upgrade 步骤没有人工 flag 面，以执行环境 env 为准；缺失回落
// DefaultGlobalConcurrencyMax；非法值同样回落但 stderr WARN（不静默吞掉配置
// 错误）。CLI 的 --global-max 保持人工显式覆盖入口。
func groupPolicyGlobalMaxFromEnv(logf func(format string, args ...any)) int {
	raw := strings.TrimSpace(os.Getenv("JUHE_AI_CONCURRENCY_GLOBAL_MAX"))
	if raw == "" {
		return groupspolicymigration.DefaultGlobalConcurrencyMax
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > groupspolicymigration.MaxGlobalConcurrencyMax {
		logf("JUHE_AI_CONCURRENCY_GLOBAL_MAX=%q 非法（需要 1-%d 的整数），回落默认 %d——请核对停写窗口执行环境的实际配置",
			raw, groupspolicymigration.MaxGlobalConcurrencyMax, groupspolicymigration.DefaultGlobalConcurrencyMax)
		return groupspolicymigration.DefaultGlobalConcurrencyMax
	}
	return value
}

// applyGroupPolicyMigration 是 revision 22 的 Apply：调用与
// migrate-group-policy CLI 同一迁移内核；needs_review 行返回错误阻断（引擎把
// detail_json 与错误写账本，账本停于 running，人工复核后重跑）。
func applyGroupPolicyMigration(ctx context.Context, dsn string) (upgradepipeline.Detail, error) {
	db, err := openPG(dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	globalMax := groupPolicyGlobalMaxFromEnv(func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "revision 22 "+format+"\n", args...)
	})
	plan, applyErr := groupspolicymigration.Apply(ctx, db, groupspolicymigration.Options{GlobalMax: globalMax})
	detail := upgradepipeline.Detail{
		"globalMax":       plan.GlobalMax,
		"mappedCount":     plan.Mapped,
		"unchangedCount":  plan.Unchanged,
		"blockedCount":    plan.Blocked,
		"appliedCount":    plan.Applied,
		"needsReviewRows": plan.NeedsReview,
	}
	if applyErr != nil {
		return detail, applyErr
	}
	fmt.Fprintf(os.Stderr, "revision 22 分组策略迁移（globalMax=%d）：update %d 行（unchanged %d；needs_review %d）\n",
		plan.GlobalMax, plan.Applied, plan.Unchanged, plan.Blocked)
	return detail, nil
}

// verifyGroupPolicyMigration 是 Apply 后的完成态核验（与 Satisfied 同一谓词，
// 逐项给出可归因计数）。
func verifyGroupPolicyMigration(ctx context.Context, dsn string) error {
	satisfied, err := groupPolicySatisfied(ctx, dsn)
	if err != nil {
		return err
	}
	if satisfied {
		return nil
	}
	db, err := openPG(dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	report, err := groupspolicymigration.VerifyPostflight(ctx, db)
	if err != nil {
		return err
	}
	if report.NonPersonalGroups > 0 {
		return fmt.Errorf("revision 22 迁移未完成：仍有 %d 行 groups.group_type 非 personal", report.NonPersonalGroups)
	}
	if report.NonPersonalAuthSettings > 0 {
		return fmt.Errorf("revision 22 迁移未完成：仍有 %d 行授权设置 group_type 非 personal", report.NonPersonalAuthSettings)
	}
	if report.InvalidPolicyGroups > 0 || report.InvalidPolicyAuthSettings > 0 {
		return fmt.Errorf("revision 22 策略列仍非两键/NULL 完成态形状（groups %d / 授权设置 %d）：%v",
			report.InvalidPolicyGroups, report.InvalidPolicyAuthSettings, report.Examples)
	}
	return errors.New("revision 22 完成态谓词未满足")
}

// ---------- revision 25：单 IP 并发限制迁至 API Key ----------
//
// API Key 单 IP 并发限制设计 §4（2026-11-19 裁决）：退役分组策略里的
// clientIpConcurrencyLimit，把存量值映射到路由策略可达的 API Key，并把分组
// 策略重写为单键 defaultSoftConcurrency 或 NULL。一个 Destructive 步骤在
// 停写窗口内：
//  1. 对每个 Key 解析 route_strategy_groups 全量绑定（不过滤 status/enabled）、
//     超级分组展开全部成员（不过滤 enabled），收集旧分组 IP 正值；
//  2. 唯一正值写入 Key；无正值写 0；多个不同正值默认 needs_review/exit 3，
//     upgrade 步骤无人工 flag 面固定 block（人工先用 CLI --conflict-policy=min
//     或手工设置 Key 值收敛）；
//  3. 分组策略重写为单键/NULL，超级分组自身行按首成员重算；成员
//     defaultSoftConcurrency 不一致进入 needs_review；
//  4. 不更新 updated_at；幂等重跑零写入。
//
// needs_review 时 Apply 零写入返回 detail：错误由 Verify 复查处以 exit 3 停止
// 账本（Apply 直接返回错误会被引擎归为 exit 1）。Satisfied/Verify 与迁移内核
// 完成态谓词同源；升级前先跑 CLI --dry-run 复核 manifest。
func keyClientIPLimitSatisfied(ctx context.Context, dsn string) (bool, error) {
	exists, err := tableExists(ctx, dsn, "juhe_business", "groups")
	if err != nil {
		return false, err
	}
	if !exists {
		return true, nil
	}
	db, err := openPG(dsn)
	if err != nil {
		return false, err
	}
	defer db.Close()
	return keyipmigration.Satisfied(ctx, db)
}

// applyKeyClientIPLimitMigration 是 revision 25 的 Apply：调用与
// migrate-key-client-ip-limit CLI 同一迁移内核。needs_review 阻断时零写入并
// 返回 detail + nil，让管线进入 Verify 并以 exit 3 停止（detail_json 记录
// manifest 摘要，账本停于 running）。
func applyKeyClientIPLimitMigration(ctx context.Context, dsn string) (upgradepipeline.Detail, error) {
	db, err := openPG(dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	plan, applyErr := keyipmigration.Apply(ctx, db, keyipmigration.Options{
		ConflictPolicy: keyipmigration.ConflictPolicyBlock,
	})
	detail := upgradepipeline.Detail{
		"keysTotal":             plan.KeysTotal,
		"keysUpdated":           plan.KeysUpdated,
		"keysPreexisting":       plan.KeysPreexisting,
		"keysUnchanged":         plan.KeysUnchanged,
		"keyColumnPresent":      plan.KeyColumnPresent,
		"groupsRewritten":       plan.GroupsRewritten,
		"superGroupsRecomputed": plan.SuperGroupsRecomputed,
		"emptySuperGroups":      plan.EmptySuperGroups,
		"conflicts":             plan.Conflicts,
		"blockedCount":          plan.Blocked,
		"appliedCount":          plan.Applied,
		"needsReview":           plan.NeedsReview,
	}
	if errors.Is(applyErr, keyipmigration.ErrNeedsReview) {
		fmt.Fprintf(os.Stderr, "revision 25 单 IP 并发限制迁移被阻断：%d 行 needs_review（零写入）；人工确认后用 CLI --conflict-policy=min 或手工设置 Key 值收敛后重跑\n",
			plan.Blocked)
		// 不把 Apply 错误交给引擎（Apply 错误 → exit 1）；由 Verify 复查失败
		// 以 exit 3 停止账本（协调裁决：needs_review → upgrade exit 3）。
		return detail, nil
	}
	if applyErr != nil {
		return detail, applyErr
	}
	fmt.Fprintf(os.Stderr, "revision 25 单 IP 并发限制迁移：Key update %d（preexisting %d / unchanged %d），分组重写 %d（超级分组重算 %d，空超级 %d），needs_review %d\n",
		plan.KeysUpdated, plan.KeysPreexisting, plan.KeysUnchanged,
		plan.GroupsRewritten, plan.SuperGroupsRecomputed, plan.EmptySuperGroups, plan.Blocked)
	return detail, nil
}

// verifyKeyClientIPLimitMigration 是 Apply 后的完成态核验（与 Satisfied 同一
// 谓词，逐项给出可归因计数）。
func verifyKeyClientIPLimitMigration(ctx context.Context, dsn string) error {
	satisfied, err := keyClientIPLimitSatisfied(ctx, dsn)
	if err != nil {
		return err
	}
	if satisfied {
		return nil
	}
	db, err := openPG(dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	report, err := keyipmigration.VerifyPostflight(ctx, db)
	if err != nil {
		return err
	}
	if !report.KeyColumnPresent {
		return errors.New("revision 25 迁移未完成：api_keys.client_ip_concurrency_limit 列不存在")
	}
	if report.LegacyIPKeyGroups > 0 {
		return fmt.Errorf("revision 25 迁移未完成：仍有 %d 个分组策略含 clientIpConcurrencyLimit", report.LegacyIPKeyGroups)
	}
	if report.InvalidPolicyGroups > 0 {
		return fmt.Errorf("revision 25 迁移未完成：%d 个分组策略不是单键/NULL 完成态形状：%v",
			report.InvalidPolicyGroups, report.Examples)
	}
	if report.InvalidKeyLimitValues > 0 {
		return fmt.Errorf("revision 25 迁移未完成：%d 个 API Key 的 client_ip_concurrency_limit 为空或越界", report.InvalidKeyLimitValues)
	}
	if report.SuperGroupMismatches > 0 {
		return fmt.Errorf("revision 25 迁移未完成：%d 个超级分组自身行与首成员不一致：%v",
			report.SuperGroupMismatches, report.Examples)
	}
	// 形状检查通过但盘点仍有 needs_review（典型：成员阈值不一致且无旧 IP
	// 值、拓扑 owner 不一致）时同样判未完成，落实设计 §4.2-7「不静默选边」。
	plan, err := keyipmigration.BuildPlan(ctx, db, keyipmigration.Options{ConflictPolicy: keyipmigration.ConflictPolicyBlock})
	if err != nil {
		return err
	}
	if plan.Blocked > 0 {
		examples := make([]string, 0, 5)
		for _, review := range plan.NeedsReview {
			if len(examples) == 5 {
				break
			}
			examples = append(examples, fmt.Sprintf("%s:%s(%s)", review.Target, review.ID, review.Reason))
		}
		return fmt.Errorf("revision 25 迁移存在 %d 行 needs_review：%v", plan.Blocked, examples)
	}
	if plan.KeysUpdated > 0 || plan.GroupsRewritten > 0 {
		return fmt.Errorf("revision 25 迁移未完成：%d 个 API Key / %d 个分组仍待写入",
			plan.KeysUpdated, plan.GroupsRewritten)
	}
	return errors.New("revision 25 完成态谓词未满足")
}

// ---------- revision 23：退役 usage shard 目录四表 ----------
//
// 2026-11-10 用户裁决：shard 目录四表没有现行需求，生产写入链路只写
// juhe_usage.usage_records，列表与清理均直接读该日分区表，四表无生产读取方。
// 一个 Destructive 步骤在停写窗口内按 FK 依赖顺序 DROP：
//  1. usage_record_shard_entries
//  2. usage_record_account_shards
//  3. usage_record_api_key_shards
//  4. usage_record_shards
//
// 四表是历史兼容/造数遗留，DROP 不可回滚；执行前必须完成可恢复备份（发布
// runbook 的停写+备份门禁）。缺失表是良性 no-op，重复执行只报告已缺席。

var usageShardCatalogTables = []string{
	"usage_record_shard_entries",
	"usage_record_account_shards",
	"usage_record_api_key_shards",
	"usage_record_shards",
}

func usageShardCatalogSatisfied(ctx context.Context, dsn string) (bool, error) {
	for _, table := range usageShardCatalogTables {
		exists, err := tableExists(ctx, dsn, "juhe_usage", table)
		if err != nil {
			return false, err
		}
		if exists {
			return false, nil
		}
	}
	return true, nil
}

func applyUsageShardCatalogRetirement(ctx context.Context, dsn string) (upgradepipeline.Detail, error) {
	satisfied, err := usageShardCatalogSatisfied(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if satisfied {
		return upgradepipeline.Detail{"dropped": 0, "alreadyRetired": true}, nil
	}
	toDrop := make([]string, 0, len(usageShardCatalogTables))
	for _, table := range usageShardCatalogTables {
		exists, err := tableExists(ctx, dsn, "juhe_usage", table)
		if err != nil {
			return nil, err
		}
		if exists {
			toDrop = append(toDrop, table)
		}
	}
	db, err := openPG(dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	dropped := 0
	for _, table := range toDrop {
		if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS juhe_usage.`+table); err != nil {
			return upgradepipeline.Detail{"dropped": dropped, "failedTable": table}, err
		}
		dropped++
	}
	if err := tx.Commit(); err != nil {
		return upgradepipeline.Detail{"dropped": dropped}, err
	}
	return upgradepipeline.Detail{"dropped": dropped, "alreadyRetired": false}, nil
}

// ---------- revision 31：授权治理简化（审批/冷却/快照/复核机制退役） ----------
//
// 2026-11-22 用户裁决：授权治理模型大简化，revision 28/29/30 未上生产仅 dev，
// 无兼容包袱，根治删除。当前 schema（pg_schema_authz_governance.go）已不再
// 定义退役对象（照 resource_authorization_blocks 撤销先例，未发布 revision
// 直接删语句不留退役语句）；存量 dev 库中 revision 28 已建的对象由本步骤在
// 单事务内退役并收敛：
//  1. DROP TABLE：resource_authorization_group_accounts、
//     authorization_notifications、resource_authorization_offer_cooldowns、
//     system_account_authorization_suspensions（四表互不引用，任意序皆安全）。
//  2. DROP COLUMN：grants 12 列（11 条 revision 28 加列 + 建表基列
//     limits_json）、sources 10 列、runtime 4 列（3 条 revision 28 加列 +
//     建表基列 limits_json）、settings 快照 2 列 + enabled（分组授权开关
//     机制取消）。引用退役列的 idx_resource_authorization_{grants,sources}_
//     pending_expiry 索引与各退役 CHECK 随列自动删除，退役 CHECK 另有显式
//     DROP 兜底；两条 limits_json quota_snapshot 部分索引（runtime/grants
//     team）已在 schema 定义层同批退役。
//  3. 状态收敛为 7 值词表（pending/active/paused/expired/revoked/returned/
//     declined）：grants 的 pending_* → pending；sources 的 dormant/
//     needs_review → pending、superseded → returned（补 ended_at，满足收敛后
//     的 ended_at CHECK）；runtime 的 needs_review → pending。旧 CHECK（含
//     会挡收敛路径的 pending_expiry 等退役 CHECK）在 UPDATE 之前显式 DROP，
//     三个新 status CHECK 在收敛后全量校验重建（等价 VALIDATED 库态）。
//  4. DELETE 授权来源 quota scope binding 行（额度 limits_json 全链退役，
//     授权绑定域随之退役；api_key 来源行与 gatewayquota 平台包不动）。
//
// DROP 不可回滚；执行前必须完成可恢复备份（发布 runbook 的停写+备份门禁）。
// 缺失对象是良性 no-op，重复执行只报告已缺席。fresh 库 ensure 即目标形状，
// Satisfied 即刻为真。存量 dev 库 IF NOT EXISTS 语义下的旧谓词 open 唯一
// 索引不在本步骤范围：词表收敛后旧谓词仅收窄命中集且永不命中退役状态，
// 约束语义仍闭合（如需换新谓词随后续停写窗口单独处理）。

var authzClaimRetiredTables = []string{
	"resource_authorization_group_accounts",
	"authorization_notifications",
	"resource_authorization_offer_cooldowns",
	"system_account_authorization_suspensions",
}

// authzClaimRetiredColumns 是四表之外的退役列（含 settings.enabled）。
// table/column 均为包内固定字面量，仅供 SQL 拼接，无注入面。
var authzClaimRetiredColumns = []struct{ table, column string }{
	{"resource_authorization_grants", "acceptance_mode"},
	{"resource_authorization_grants", "accepted_at"},
	{"resource_authorization_grants", "accepted_by"},
	{"resource_authorization_grants", "team_approved_at"},
	{"resource_authorization_grants", "team_approved_by"},
	{"resource_authorization_grants", "owner_approved_at"},
	{"resource_authorization_grants", "owner_approved_by"},
	{"resource_authorization_grants", "pending_expires_at"},
	{"resource_authorization_grants", "expired_from_status"},
	{"resource_authorization_grants", "legacy_basis"},
	{"resource_authorization_grants", "legacy_review_deadline"},
	{"resource_authorization_sources", "acceptance_mode"},
	{"resource_authorization_sources", "needs_review_at"},
	{"resource_authorization_sources", "needs_review_reason"},
	{"resource_authorization_sources", "needs_review_detail_json"},
	{"resource_authorization_sources", "accepted_source_revision"},
	{"resource_authorization_sources", "observed_source_revision"},
	{"resource_authorization_sources", "accepted_source_revision_version"},
	{"resource_authorization_sources", "revision_version"},
	{"resource_authorization_sources", "pending_expires_at"},
	{"resource_authorization_sources", "expired_from_status"},
	{"resource_authorizations", "status_reason"},
	{"resource_authorizations", "status_changed_at"},
	{"resource_authorizations", "acceptance_mode"},
	{"group_authorization_settings", "snapshot_revision"},
	{"group_authorization_settings", "snapshot_mode"},
	{"group_authorization_settings", "enabled"},
	// revision 31 补删批（2026-11-22 额度全链退役裁决）：limits_json 是
	// resource_authorizations / resource_authorization_grants 的建表内联基列
	//（非 revision 28 加列），schema 定义层已原位删除；存量 dev 库由本步骤
	// DROP。依赖该列的两条 quota_snapshot 部分索引与授权 scope binding seed
	// 回填臂同批退役（引用 limits_json 的 CHECK 不存在）。
	{"resource_authorization_grants", "limits_json"},
	{"resource_authorizations", "limits_json"},
	// 额度域最后一处残壳列（2026-11-22 补删）：jobs 可用性投影排序索引表的
	// 授权额度标志，schema 定义层已原位删除，写入点随额度闸门链退役；存量
	// dev 库由本步骤 DROP（CHECK 由列 DROP 连带移除）。
	{"account_list_availability_projection_index", "authorization_quota_exceeded"},
}

// authzClaimRetiredChecks 是先于状态收敛显式 DROP 的退役/旧值 CHECK 约束
// （列 DROP 也会自动带走引用退役列的 CHECK，显式列举保证收敛路径确定）。
var authzClaimRetiredChecks = []struct{ table, constraint string }{
	{"resource_authorization_grants", "resource_authorization_grants_status_check"},
	{"resource_authorization_grants", "resource_authorization_grants_acceptance_mode_check"},
	{"resource_authorization_grants", "resource_authorization_grants_pending_expiry_check"},
	{"resource_authorization_sources", "resource_authorization_sources_status_check"},
	{"resource_authorization_sources", "resource_authorization_sources_dormant_check"},
	{"resource_authorization_sources", "resource_authorization_sources_accepted_revision_check"},
	{"resource_authorization_sources", "resource_authorization_sources_pending_expiry_check"},
	{"resource_authorizations", "resource_authorizations_status_check"},
	{"group_authorization_settings", "group_authorization_settings_snapshot_mode_check"},
}

// authzClaimSimplificationSatisfied：四张退役表全部缺席、grants status
// CHECK 已无旧审批词表（pending_owner_approval）、授权来源 quota scope
// binding 行清零。Apply 单事务原子性保证判据达成时列/CHECK/数据收敛与
// 绑定清除已同批完成。
// teamMemberHistoryRetirementSatisfied 判定 revision 32 目标形状：成员表
// status/removed_at 两列已删（历史行随列消失）、全列唯一索引在位。
func teamMemberHistoryRetirementSatisfied(ctx context.Context, dsn string) (bool, error) {
	db, err := openPG(dsn)
	if err != nil {
		return false, err
	}
	defer db.Close()
	var statusCol, removedCol, uniqueIdx int
	if err := db.QueryRowContext(ctx,
		`SELECT
		   (SELECT count(*) FROM information_schema.columns
		     WHERE table_schema = 'juhe_business' AND table_name = 'system_team_members' AND column_name = 'status'),
		   (SELECT count(*) FROM information_schema.columns
		     WHERE table_schema = 'juhe_business' AND table_name = 'system_team_members' AND column_name = 'removed_at'),
		   (SELECT count(*) FROM pg_indexes
		     WHERE schemaname = 'juhe_business' AND tablename = 'system_team_members'
		       AND indexname = 'idx_system_team_members_team_account_unique')`).
		Scan(&statusCol, &removedCol, &uniqueIdx); err != nil {
		return false, err
	}
	return statusCol == 0 && removedCol == 0 && uniqueIdx == 1, nil
}

// applyTeamMemberHistoryRetirement 在单事务内完成：DELETE 存量历史成员行 →
// DROP 旧索引与支撑列 → CREATE 新形状索引。
func applyTeamMemberHistoryRetirement(ctx context.Context, dsn string) (upgradepipeline.Detail, error) {
	satisfied, err := teamMemberHistoryRetirementSatisfied(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if satisfied {
		return upgradepipeline.Detail{"removedRows": 0, "droppedColumns": 0, "alreadyRetired": true}, nil
	}
	db, err := openPG(dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// 历史成员行先清（列仍在时按 status 判定；行随列退役一并消失）。
	result, err := tx.ExecContext(ctx,
		`DELETE FROM juhe_business.system_team_members WHERE status = 'removed'`)
	if err != nil {
		return nil, err
	}
	removedRows, _ := result.RowsAffected()

	// 旧索引显式退役（DROP COLUMN 对多列索引的隐式瘦身不如显式重建可控）。
	for _, idx := range []string{
		"idx_system_team_members_team",
		"idx_system_team_members_team_status_joined",
		"idx_system_team_members_account",
		"idx_system_team_members_active_unique",
	} {
		if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS juhe_business.`+idx); err != nil {
			return nil, err
		}
	}

	// 支撑列退役。
	if _, err := tx.ExecContext(ctx,
		`ALTER TABLE juhe_business.system_team_members
		 DROP COLUMN IF EXISTS status,
		 DROP COLUMN IF EXISTS removed_at`); err != nil {
		return nil, err
	}

	// 新形状索引（成员列表排序 / 账号反查 / 全列唯一）。
	for _, ddl := range []string{
		`CREATE INDEX IF NOT EXISTS idx_system_team_members_team_joined ON juhe_business.system_team_members(team_id, joined_at ASC, id ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_system_team_members_account ON juhe_business.system_team_members(system_account_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_system_team_members_team_account_unique ON juhe_business.system_team_members(team_id, system_account_id)`,
	} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "revision 32 历史成员退役：清理历史成员 %d 行、DROP status/removed_at 两列、重建成员表索引", removedRows)
	return upgradepipeline.Detail{"removedRows": removedRows, "droppedColumns": 2}, nil
}

func authzClaimSimplificationSatisfied(ctx context.Context, dsn string) (bool, error) {
	for _, table := range authzClaimRetiredTables {
		exists, err := tableExists(ctx, dsn, "juhe_business", table)
		if err != nil {
			return false, err
		}
		if exists {
			return false, nil
		}
	}
	// Satisfied 必须与 Verify 同源：三表 status CHECK 已存在且不含退役词表。
	// 只查 grants 会让 production revision 26 形状被误判 satisfied 而 adopt，
	// 退役列/旧词表永远不会执行（T248 生产形状演练实锤）。
	for _, check := range []struct {
		table      string
		retiredTok string
	}{
		{"resource_authorization_grants", "pending_owner_approval"},
		{"resource_authorization_sources", "dormant"},
		{"resource_authorizations", "needs_review"},
	} {
		total, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM pg_constraint c
			 JOIN pg_class r ON r.oid = c.conrelid
			 JOIN pg_namespace n ON n.oid = r.relnamespace
			 WHERE n.nspname = 'juhe_business' AND r.relname = $1
			   AND c.conname = $2`, check.table, check.table+"_status_check")
		if err != nil {
			return false, err
		}
		if total != 1 {
			return false, nil
		}
		bad, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM pg_constraint c
			 JOIN pg_class r ON r.oid = c.conrelid
			 JOIN pg_namespace n ON n.oid = r.relnamespace
			 WHERE n.nspname = 'juhe_business' AND r.relname = $1
			   AND c.conname = $2
			   AND pg_get_constraintdef(c.oid) LIKE '%`+check.retiredTok+`%'`,
			check.table, check.table+"_status_check")
		if err != nil {
			return false, err
		}
		if bad != 0 {
			return false, nil
		}
	}
	// 退役列必须全部缺席（含 limits_json 等建表基列）；否则 Apply 的 DROP
	// 不会执行，postflight 必失败。
	for _, col := range authzClaimRetiredColumns {
		exists, err := columnExists(ctx, dsn, "juhe_business", col.table, col.column)
		if err != nil {
			return false, err
		}
		if exists {
			return false, nil
		}
	}
	// 补删批：授权来源 quota scope binding 行清零（api_key 来源行不动）。
	// fresh 库绑定表未建时按 0 行处理（sqlScalar fresh 语义）。
	bindings, err := sqlScalar(ctx, dsn,
		`SELECT count(*) FROM juhe_business.request_quota_hourly_window_scope_bindings
		 WHERE source_type = 'resource_authorization_grant'`)
	if err != nil {
		return false, err
	}
	return bindings == 0, nil
}

func applyAuthzClaimSimplification(ctx context.Context, dsn string) (upgradepipeline.Detail, error) {
	satisfied, err := authzClaimSimplificationSatisfied(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if satisfied {
		return upgradepipeline.Detail{"droppedTables": 0, "droppedColumns": 0, "alreadyRetired": true}, nil
	}
	db, err := openPG(dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// 表存在性预检计数（DROP IF EXISTS 本身幂等，预检只为 Detail 报告）。
	droppedTables := 0
	for _, table := range authzClaimRetiredTables {
		var exists int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM information_schema.tables WHERE table_schema = 'juhe_business' AND table_name = $1`,
			table).Scan(&exists); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS juhe_business.`+table); err != nil {
			return upgradepipeline.Detail{"droppedTables": droppedTables, "failedTable": table}, err
		}
		droppedTables += exists
	}

	// 列退役（IF EXISTS 幂等；依赖退役列的索引与 CHECK 由 PG 自动删除）。
	droppedColumns := 0
	for _, col := range authzClaimRetiredColumns {
		var exists int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM information_schema.columns WHERE table_schema = 'juhe_business' AND table_name = $1 AND column_name = $2`,
			col.table, col.column).Scan(&exists); err != nil {
			return upgradepipeline.Detail{"droppedTables": droppedTables, "droppedColumns": droppedColumns}, err
		}
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE juhe_business.`+col.table+` DROP COLUMN IF EXISTS `+col.column); err != nil {
			return upgradepipeline.Detail{"droppedTables": droppedTables, "droppedColumns": droppedColumns, "failedColumn": col.table + "." + col.column}, err
		}
		droppedColumns += exists
	}

	// 旧 CHECK 显式退役（IF EXISTS 幂等；在状态收敛前删除，避免旧
	// pending_expiry 等不变式挡住 pending 归一路径）。
	droppedChecks := 0
	for _, check := range authzClaimRetiredChecks {
		var exists int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM pg_constraint c
			 JOIN pg_class r ON r.oid = c.conrelid
			 JOIN pg_namespace n ON n.oid = r.relnamespace
			 WHERE n.nspname = 'juhe_business' AND r.relname = $1 AND c.conname = $2`,
			check.table, check.constraint).Scan(&exists); err != nil {
			return upgradepipeline.Detail{"droppedTables": droppedTables, "droppedColumns": droppedColumns}, err
		}
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE juhe_business.`+check.table+` DROP CONSTRAINT IF EXISTS `+check.constraint); err != nil {
			return upgradepipeline.Detail{"droppedTables": droppedTables, "droppedColumns": droppedColumns, "failedConstraint": check.constraint}, err
		}
		droppedChecks += exists
	}

	// 存量状态收敛为 7 值词表。superseded → returned 时补 ended_at（取
	// NOT NULL 的 updated_at 兜底），满足收敛后的 ended_at CHECK。
	converge := func(label, statement string) (int, error) {
		result, err := tx.ExecContext(ctx, statement)
		if err != nil {
			return 0, fmt.Errorf("%s 收敛失败: %w", label, err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return 0, err
		}
		return int(affected), nil
	}
	grantsPending, err := converge("grants pending",
		`UPDATE juhe_business.resource_authorization_grants SET status = 'pending'
		 WHERE status IN ('pending_owner_approval','pending_team_approval','pending_member_acceptance')`)
	if err != nil {
		return upgradepipeline.Detail{"droppedTables": droppedTables, "droppedColumns": droppedColumns, "droppedChecks": droppedChecks}, err
	}
	sourcesPending, err := converge("sources pending",
		`UPDATE juhe_business.resource_authorization_sources SET status = 'pending'
		 WHERE status IN ('dormant','needs_review')`)
	if err != nil {
		return upgradepipeline.Detail{"droppedTables": droppedTables, "droppedColumns": droppedColumns, "droppedChecks": droppedChecks}, err
	}
	sourcesSuperseded, err := converge("sources superseded",
		`UPDATE juhe_business.resource_authorization_sources
		   SET status = 'returned', ended_at = COALESCE(ended_at, updated_at)
		 WHERE status = 'superseded'`)
	if err != nil {
		return upgradepipeline.Detail{"droppedTables": droppedTables, "droppedColumns": droppedColumns, "droppedChecks": droppedChecks}, err
	}
	runtimePending, err := converge("runtime pending",
		`UPDATE juhe_business.resource_authorizations SET status = 'pending' WHERE status = 'needs_review'`)
	if err != nil {
		return upgradepipeline.Detail{"droppedTables": droppedTables, "droppedColumns": droppedColumns, "droppedChecks": droppedChecks}, err
	}

	// 三个 status CHECK 重建为 7 值词表（收敛后数据必然满足，直接全量校验
	// 建立，库态等价于 schema DO 块 + VALIDATE）。
	rebuiltChecks := 0
	for _, check := range []struct{ table, constraint string }{
		{"resource_authorization_grants", "resource_authorization_grants_status_check"},
		{"resource_authorization_sources", "resource_authorization_sources_status_check"},
		{"resource_authorizations", "resource_authorizations_status_check"},
	} {
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE juhe_business.`+check.table+
				` ADD CONSTRAINT `+check.constraint+
				` CHECK (status IN ('pending','active','paused','expired','revoked','returned','declined'))`); err != nil {
			return upgradepipeline.Detail{
				"droppedTables": droppedTables, "droppedColumns": droppedColumns,
				"droppedChecks": droppedChecks, "failedConstraint": check.constraint,
			}, err
		}
		rebuiltChecks++
	}

	// 补删批：授权来源 quota scope binding 行清除（额度 limits_json 全链
	// 退役，授权绑定域随之退役；api_key 来源行不动）。
	bindingResult, err := tx.ExecContext(ctx,
		`DELETE FROM juhe_business.request_quota_hourly_window_scope_bindings
		 WHERE source_type = 'resource_authorization_grant'`)
	if err != nil {
		return upgradepipeline.Detail{
			"droppedTables": droppedTables, "droppedColumns": droppedColumns,
			"droppedChecks": droppedChecks, "failedStatement": "delete quota scope bindings",
		}, err
	}
	deletedBindings, err := bindingResult.RowsAffected()
	if err != nil {
		return upgradepipeline.Detail{"droppedTables": droppedTables, "droppedColumns": droppedColumns}, err
	}

	if err := tx.Commit(); err != nil {
		return upgradepipeline.Detail{"droppedTables": droppedTables, "droppedColumns": droppedColumns}, err
	}
	fmt.Fprintf(os.Stderr, "revision 31 授权治理简化：DROP 表 %d、列 %d、约束 %d，重建 status CHECK %d；状态收敛 grants %d、sources %d+%d、runtime %d；授权 quota 绑定清除 %d\n",
		droppedTables, droppedColumns, droppedChecks, rebuiltChecks,
		grantsPending, sourcesPending, sourcesSuperseded, runtimePending, deletedBindings)
	return upgradepipeline.Detail{
		"droppedTables":             droppedTables,
		"droppedColumns":            droppedColumns,
		"droppedChecks":             droppedChecks,
		"statusChecksRebuilt":       rebuiltChecks,
		"grantsPendingNormalized":   grantsPending,
		"sourcesPendingNormalized":  sourcesPending,
		"sourcesSupersededReturned": sourcesSuperseded,
		"runtimePendingNormalized":  runtimePending,
		"quotaScopeBindingsDeleted": int(deletedBindings),
		"alreadyRetired":            false,
	}, nil
}

// verifyAuthzClaimSimplification：四表缺席 + 三个 status CHECK 存在且词表
// 不含退役状态 + 全部退役列缺席。
func verifyAuthzClaimSimplification(ctx context.Context, dsn string) error {
	satisfied, err := authzClaimSimplificationSatisfied(ctx, dsn)
	if err != nil {
		return err
	}
	if !satisfied {
		return errors.New("revision 31 授权治理简化未收敛：退役表仍存在或 grants status CHECK 仍含旧审批词表")
	}
	for _, check := range []struct {
		table      string
		retiredTok string
	}{
		{"resource_authorization_grants", "pending_owner_approval"},
		{"resource_authorization_sources", "dormant"},
		{"resource_authorizations", "needs_review"},
	} {
		total, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM pg_constraint c
			 JOIN pg_class r ON r.oid = c.conrelid
			 JOIN pg_namespace n ON n.oid = r.relnamespace
			 WHERE n.nspname = 'juhe_business' AND r.relname = $1
			   AND c.conname = $2`, check.table, check.table+"_status_check")
		if err != nil {
			return err
		}
		if total != 1 {
			return fmt.Errorf("revision 31 核验失败：%s 缺少收敛后的 status CHECK", check.table)
		}
		bad, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM pg_constraint c
			 JOIN pg_class r ON r.oid = c.conrelid
			 JOIN pg_namespace n ON n.oid = r.relnamespace
			 WHERE n.nspname = 'juhe_business' AND r.relname = $1
			   AND c.conname = $2
			   AND pg_get_constraintdef(c.oid) LIKE '%`+check.retiredTok+`%'`,
			check.table, check.table+"_status_check")
		if err != nil {
			return err
		}
		if bad != 0 {
			return fmt.Errorf("revision 31 核验失败：%s status CHECK 仍含退役状态 %s", check.table, check.retiredTok)
		}
	}
	for _, col := range authzClaimRetiredColumns {
		exists, err := columnExists(ctx, dsn, "juhe_business", col.table, col.column)
		if err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("revision 31 核验失败：退役列 %s.%s 仍存在", col.table, col.column)
		}
	}
	// 补删批：授权来源 quota scope binding 行清零（api_key 来源行不动）。
	bindings, err := sqlScalar(ctx, dsn,
		`SELECT count(*) FROM juhe_business.request_quota_hourly_window_scope_bindings
		 WHERE source_type = 'resource_authorization_grant'`)
	if err != nil {
		return err
	}
	if bindings != 0 {
		return fmt.Errorf("revision 31 核验失败：仍有 %d 条授权来源 quota scope binding 行", bindings)
	}
	return nil
}

// ---------- revision 33：归还退役与授权状态词表收敛 ----------
//
// 2026-11-23 用户裁决：归还（return）动作退役——接收方终止使用只有「停用」
// 一条路径（可逆，可重新启用），授权方终止对方使用走「回收」（不可逆）。
// 当前 schema（pg_schema_authz_governance.go）已原位收敛为 6 值词表并删除
// sources 的归还时间/归还人两列（照未发布 revision 撤销先例，不留退役语句）；
// 存量 dev 库的 7 值 status CHECK、四分支 ended_at CHECK、两列与
// status='returned' 行由本步骤在单事务内退役并收敛：
//  1. UPDATE 三表：grants / sources / runtime 的 status='returned' →
//     'paused'（接收方终止使用等价停用，非终态）。grants / sources 同步
//     清空 ended_at / ended_reason（runtime 表无这两列只翻状态）；sources
//     行另清归还时间/归还人两列值。
//  2. ALTER TABLE resource_authorization_sources DROP COLUMN IF EXISTS
//     returned_at / returned_by；ALTER TABLE resource_authorizations
//     ADD COLUMN IF NOT EXISTS grantee_paused_at text（接收方停用标记，
//     授权发送与领取设计 §7.1/§9.2）。
//  3. 旧 3 个 status CHECK 与 grants/sources 两条 ended_at CHECK 显式 DROP，
//     ADD 新 6 值 status CHECK（pending/active/paused/expired/revoked/
//     declined，约束名与 schema 定义一致）与终态三分支（expired/revoked/
//     declined）ended_at CHECK；收敛后数据必然满足，直接全量校验建立
//     （等价 VALIDATED 库态）。
//
// DROP 不可回滚；执行前必须完成可恢复备份（发布 runbook 的停写+备份门禁）。
// 缺失对象是良性 no-op，重复执行零写入（Satisfied 即真时 Apply 空跑）。
// fresh 库 ensure 即目标形状，Satisfied 即刻为真。

// authzReturnRetirementSatisfied 判定 revision 33 目标形状：三表 status
// CHECK 均不含 returned 词表、sources 无 returned_at 列、runtime 有
// grantee_paused_at 列（接收方停用标记，防定义层/迁移再漂移）、三表无
// status='returned' 行。Satisfied 与 Verify 同源；Apply 单事务原子性保证
// 判据达成时数据收敛、列退役/加列与 CHECK 重建已同批完成。
func authzReturnRetirementSatisfied(ctx context.Context, dsn string) (bool, error) {
	for _, table := range []string{
		"resource_authorization_grants",
		"resource_authorization_sources",
		"resource_authorizations",
	} {
		// 旧词表残留判定（约束缺席按 0 计——无 CHECK 即无 returned 词表，
		// 数据面由下方行数谓词兜底）。
		bad, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM pg_constraint c
			 JOIN pg_class r ON r.oid = c.conrelid
			 JOIN pg_namespace n ON n.oid = r.relnamespace
			 WHERE n.nspname = 'juhe_business' AND r.relname = $1
			   AND c.conname = $2
			   AND pg_get_constraintdef(c.oid) LIKE '%returned%'`,
			table, table+"_status_check")
		if err != nil {
			return false, err
		}
		if bad != 0 {
			return false, nil
		}
		rows, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM juhe_business.`+table+` WHERE status = 'returned'`)
		if err != nil {
			return false, err
		}
		if rows != 0 {
			return false, nil
		}
	}
	// sources 归还时间列已退役（returned_by 与 returned_at 同批 DROP，
	// 列对存在性判定只需锚 returned_at）。
	returnedAt, err := sqlScalar(ctx, dsn,
		`SELECT count(*) FROM information_schema.columns
		 WHERE table_schema = 'juhe_business' AND table_name = 'resource_authorization_sources'
		   AND column_name = 'returned_at'`)
	if err != nil {
		return false, err
	}
	if returnedAt != 0 {
		return false, nil
	}
	// runtime 接收方停用标记列已就位（fresh 库由建表 DDL 提供，存量库由本
	// 步骤 ADD COLUMN 提供；缺失即形状漂移，Satisfied 不真）。
	granteePausedAt, err := sqlScalar(ctx, dsn,
		`SELECT count(*) FROM information_schema.columns
		 WHERE table_schema = 'juhe_business' AND table_name = 'resource_authorizations'
		   AND column_name = 'grantee_paused_at'`)
	if err != nil {
		return false, err
	}
	return granteePausedAt != 0, nil
}

// applyAuthzReturnRetirement 在单事务内完成：三表 returned → paused 归并
// （清 ended 字段与 sources 归还列值）→ 归还两列 DROP + runtime 接收方停用
// 标记列 ADD（§9.2）→ 旧 5 条 CHECK DROP + 新 6 值 status / 终态三分支
// ended CHECK 重建。
func applyAuthzReturnRetirement(ctx context.Context, dsn string) (upgradepipeline.Detail, error) {
	satisfied, err := authzReturnRetirementSatisfied(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if satisfied {
		return upgradepipeline.Detail{"convergedRows": 0, "droppedColumns": 0, "alreadyRetired": true}, nil
	}
	db, err := openPG(dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// (a0) 兼容 production revision 26 形状：归还功能尚未上线时 sources 没有
	// returned_at/returned_by 两列，而下方归并 UPDATE 需要写它们。先幂等补列
	// （nullable text，元数据级变更），归并后由 (b) 与 fresh 契约一并 DROP；
	// 已有两列的库此步 no-op。
	if _, err := tx.ExecContext(ctx,
		`ALTER TABLE juhe_business.resource_authorization_sources
		 ADD COLUMN IF NOT EXISTS returned_at text,
		 ADD COLUMN IF NOT EXISTS returned_by text`); err != nil {
		return nil, err
	}

	// (a) 存量归并：returned → paused（非终态）。grants/sources 同步清空
	// ended_at / ended_reason（两表有该两列且 paused 非终态必须为空）；
	// runtime 表无这两列只翻状态；sources 行另清归还时间/归还人（值随步骤
	// b 列退役一并消失，显式清值保证任何中间态也满足归并口径）。
	converge := func(label, statement string) (int, error) {
		result, err := tx.ExecContext(ctx, statement)
		if err != nil {
			return 0, fmt.Errorf("%s 收敛失败: %w", label, err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return 0, err
		}
		return int(affected), nil
	}
	grantsReturned, err := converge("grants returned",
		`UPDATE juhe_business.resource_authorization_grants
		   SET status = 'paused', ended_at = NULL, ended_reason = NULL
		 WHERE status = 'returned'`)
	if err != nil {
		return nil, err
	}
	sourcesReturned, err := converge("sources returned",
		`UPDATE juhe_business.resource_authorization_sources
		   SET status = 'paused', ended_at = NULL, ended_reason = NULL,
		       returned_at = NULL, returned_by = NULL
		 WHERE status = 'returned'`)
	if err != nil {
		return nil, err
	}
	// runtime（resource_authorizations）表无 ended_at/ended_reason 列（终止
	// 元数据只有 revoked_at/revoked_reason），只翻状态不清列。
	runtimeReturned, err := converge("runtime returned",
		`UPDATE juhe_business.resource_authorizations
		   SET status = 'paused'
		 WHERE status = 'returned'`)
	if err != nil {
		return nil, err
	}

	// (b) sources 归还时间/归还人两列退役（IF EXISTS 幂等）；runtime 接收方
	// 停用标记列就位（IF NOT EXISTS 幂等，授权发送与领取设计 §7.1/§9.2——
	// 存量库由本步骤 ADD，fresh 库建表 DDL 已含、此处 no-op）。
	if _, err := tx.ExecContext(ctx,
		`ALTER TABLE juhe_business.resource_authorization_sources
		 DROP COLUMN IF EXISTS returned_at,
		 DROP COLUMN IF EXISTS returned_by`); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`ALTER TABLE juhe_business.resource_authorizations
		 ADD COLUMN IF NOT EXISTS grantee_paused_at text`); err != nil {
		return nil, err
	}

	// (c) 旧 CHECK 显式退役（同名词表已过时，先 DROP 后 ADD 换新定义）。
	droppedChecks := 0
	for _, check := range []struct{ table, constraint string }{
		{"resource_authorization_grants", "resource_authorization_grants_status_check"},
		{"resource_authorization_sources", "resource_authorization_sources_status_check"},
		{"resource_authorizations", "resource_authorizations_status_check"},
		{"resource_authorization_grants", "resource_authorization_grants_ended_at_check"},
		{"resource_authorization_sources", "resource_authorization_sources_ended_at_check"},
	} {
		var exists int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM pg_constraint c
			 JOIN pg_class r ON r.oid = c.conrelid
			 JOIN pg_namespace n ON n.oid = r.relnamespace
			 WHERE n.nspname = 'juhe_business' AND r.relname = $1 AND c.conname = $2`,
			check.table, check.constraint).Scan(&exists); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE juhe_business.`+check.table+` DROP CONSTRAINT IF EXISTS `+check.constraint); err != nil {
			return nil, err
		}
		droppedChecks += exists
	}

	// 新 CHECK 重建为 6 值词表与终态三分支（收敛后数据必然满足，直接全量
	// 校验建立，库态等价于 schema DO 块 + VALIDATE）。
	statusChecksRebuilt := 0
	endedChecksRebuilt := 0
	for _, check := range []struct {
		table, constraint, definition string
		ended                         bool
	}{
		{"resource_authorization_grants", "resource_authorization_grants_status_check",
			`CHECK (status IN ('pending','active','paused','expired','revoked','declined'))`, false},
		{"resource_authorization_sources", "resource_authorization_sources_status_check",
			`CHECK (status IN ('pending','active','paused','expired','revoked','declined'))`, false},
		{"resource_authorizations", "resource_authorizations_status_check",
			`CHECK (status IN ('pending','active','paused','expired','revoked','declined'))`, false},
		{"resource_authorization_grants", "resource_authorization_grants_ended_at_check",
			`CHECK (status NOT IN ('expired','revoked','declined') OR ended_at IS NOT NULL)`, true},
		{"resource_authorization_sources", "resource_authorization_sources_ended_at_check",
			`CHECK (status NOT IN ('revoked','declined','expired') OR ended_at IS NOT NULL)`, true},
	} {
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE juhe_business.`+check.table+
				` ADD CONSTRAINT `+check.constraint+
				` `+check.definition); err != nil {
			return nil, err
		}
		if check.ended {
			endedChecksRebuilt++
		} else {
			statusChecksRebuilt++
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "revision 33 归还退役：状态归并 grants %d、sources %d、runtime %d，DROP 归还两列，DROP 旧 CHECK %d，重建 status %d + ended %d\n",
		grantsReturned, sourcesReturned, runtimeReturned, droppedChecks, statusChecksRebuilt, endedChecksRebuilt)
	return upgradepipeline.Detail{
		"grantsReturned":      grantsReturned,
		"sourcesReturned":     sourcesReturned,
		"runtimeReturned":     runtimeReturned,
		"droppedColumns":      2,
		"droppedChecks":       droppedChecks,
		"statusChecksRebuilt": statusChecksRebuilt,
		"endedChecksRebuilt":  endedChecksRebuilt,
		"alreadyRetired":      false,
	}, nil
}

// verifyAuthzReturnRetirement：三表 status CHECK 词表不含 returned +
// sources 归还时间列缺席 + runtime grantee_paused_at 列在位 + 三表无
// returned 行（与 Satisfied 同源）。
func verifyAuthzReturnRetirement(ctx context.Context, dsn string) error {
	satisfied, err := authzReturnRetirementSatisfied(ctx, dsn)
	if err != nil {
		return err
	}
	if !satisfied {
		return errors.New("revision 33 归还退役核验未通过：status CHECK 仍含 returned 词表、sources 归还时间列仍在、runtime 缺 grantee_paused_at 列或库内仍有 returned 行")
	}
	return nil
}

// ---------- revision 38：目标 schema 最后一批字段/旧表收敛 ----------
//
// 供应商与上游协议面重构设计 §9.11/§9.4（2026-11-28 收口批，T253）。单事务
// 在停写窗口内完成五步（顺序固定）：
//  1. ALTER TABLE accounts RENAME COLUMN type TO account_type（§9.4 权威
//     口径：物理列直接重命名，NOT NULL 数据随列保留；旧索引
//     idx_accounts_system_account_type_lookup 的列引用由 PG 随 RENAME 自动
//     改写，索引名不变、形状摘要与 fresh 相等）；
//  1b. accounts_type_not_null 命名约束条件 RENAME 为
//     accounts_account_type_not_null（RENAME COLUMN 不改写 PG 自动 NOT NULL
//     约束名，不改会让形状摘要与 fresh 不等，HEAD 矩阵自检实锤；约束缺席时
//     跳过）；
//  2. ALTER TABLE accounts DROP COLUMN IF EXISTS protocol_code /
//     protocol_version（协议身份由连接 preset registry surface 派生，
//     gateway/jobs/shared 读写面已随同批二进制切换为
//     shared/platform/accountidentity 派生投影）；
//  3. DROP TABLE IF EXISTS protocol_endpoint_families / protocols（无读方
//     旧表；families 先删以满足其对 protocols 的复合外键依赖）；
//  4. 单源补建六条引用 account_type 的索引（fresh DDL 加法相的列守卫 DO 块
//     在旧形状库上跳过它们；RENAME 后同名旧索引已被 PG 自动改写，IF NOT
//     EXISTS no-op，仅兜底历史缺失）；
//  5. 以 fresh DDL 同文改写 account-list-projection-pg-dirty-triggers（单源
//     schema.SchemaStatementSQLBySource；该语句本体是形状自适应 DO 复合体，
//     本步骤已先完成更名/删列，account_type 在位故走 fresh 分支，行为与
//     fresh 原文等价——rev37 第 5 步执行时旧列仍在，走 rev37 时点冻结文本
//     schema.DirtyTriggersStatementLegacySQL；加法相旧形状库只走触发器
//     卸载分支（2026-11-29 用户裁决放弃途经兼容），见
//     pg_schema_dirty_triggers_shape.go）——旧函数体 ROW 比较引用退役列名，
//     DROP 后不刷新会让下一次账户 UPDATE 的语句级触发器执行报 42703。
//
// Destructive=true、RequiredBeforeStartup=true：新二进制读写 account_type 并
// 由 registry 派生协议身份，expand 相 blocked（T213 先例，必须 --phase=all
// 停写窗口执行）；DROP 不可回滚，执行前必须完成可恢复备份。fresh 库 ensure
// 即目标形状，Satisfied 即刻为真。Satisfied/Verify 同源（type 列缺席 +
// account_type 在位 + protocol 两列缺席 + 两旧表缺席）。

func accountFinalConvergenceSatisfied(ctx context.Context, dsn string) (bool, error) {
	// 旧 type 列必须已重命名（缺席）。
	typeColumn, err := columnExists(ctx, dsn, "juhe_business", "accounts", "type")
	if err != nil {
		return false, err
	}
	if typeColumn {
		return false, nil
	}
	// 新 account_type 列必须在位（防形状漂移，与 revision 33 grantee_paused_at
	// 判据同款）。
	accountTypeColumn, err := columnExists(ctx, dsn, "juhe_business", "accounts", "account_type")
	if err != nil {
		return false, err
	}
	if !accountTypeColumn {
		return false, nil
	}
	// protocol 两列必须缺席。
	for _, column := range []string{"protocol_code", "protocol_version"} {
		exists, err := columnExists(ctx, dsn, "juhe_business", "accounts", column)
		if err != nil {
			return false, err
		}
		if exists {
			return false, nil
		}
	}
	// 两旧表必须缺席。
	for _, table := range []string{"protocols", "protocol_endpoint_families"} {
		exists, err := tableExists(ctx, dsn, "juhe_business", table)
		if err != nil {
			return false, err
		}
		if exists {
			return false, nil
		}
	}
	return true, nil
}

func applyAccountFinalConvergence(ctx context.Context, dsn string) (upgradepipeline.Detail, error) {
	satisfied, err := accountFinalConvergenceSatisfied(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if satisfied {
		return upgradepipeline.Detail{"renamedTypeColumn": false, "droppedColumns": 0, "droppedTables": 0, "alreadyRetired": true}, nil
	}
	db, err := openPG(dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// fresh DDL 的函数/触发器语句按 schema 内未限定名书写（步骤 (4) 的 dirty
	// 触发器同文，EnsurePostgres 以 SET search_path 前缀执行）；迁移事务必须
	// 复现该前置条件，否则 CREATE FUNCTION 阶段函数体校验会报
	// relation "accounts" does not exist（revision 37 apply.go 同款前置，
	// HEAD 矩阵自检真实 PG 实锤）。
	if _, err := tx.ExecContext(ctx, `SET LOCAL search_path TO juhe_business, public`); err != nil {
		return nil, fmt.Errorf("设置 search_path 失败: %w", err)
	}

	// (1) type → account_type 重命名（fresh 形状库此列已缺席，直接跳过）。
	renamed := false
	var typeColumn int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM information_schema.columns
		 WHERE table_schema = 'juhe_business' AND table_name = 'accounts' AND column_name = 'type'`).
		Scan(&typeColumn); err != nil {
		return nil, err
	}
	if typeColumn > 0 {
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE juhe_business.accounts RENAME COLUMN type TO account_type`); err != nil {
			return upgradepipeline.Detail{"renamedTypeColumn": false}, fmt.Errorf("重命名 accounts.type 失败: %w", err)
		}
		renamed = true
	}

	// (1b) NOT NULL 命名约束随列更名：RENAME COLUMN 不改写 PG 自动命名的
	// accounts_type_not_null（旧列 NOT NULL 的自动约束名），会让形状摘要与
	// fresh（accounts_account_type_not_null）不等（HEAD 矩阵自检实锤）。条件
	// RENAME，约束缺席（PG<14 不落 NOT NULL 约束行）时跳过。
	renamedNotNullConstraint := false
	var oldNotNull int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_constraint
		 WHERE conrelid = 'juhe_business.accounts'::regclass AND conname = 'accounts_type_not_null'`).
		Scan(&oldNotNull); err != nil {
		return nil, err
	}
	if oldNotNull > 0 {
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE juhe_business.accounts RENAME CONSTRAINT accounts_type_not_null TO accounts_account_type_not_null`); err != nil {
			return upgradepipeline.Detail{"renamedTypeColumn": renamed}, fmt.Errorf("重命名 accounts_type_not_null 约束失败: %w", err)
		}
		renamedNotNullConstraint = true
	}

	// (2) protocol 两列退役（IF EXISTS 幂等；引用它们的 CHECK/索引随列自动删除）。
	droppedColumns := 0
	for _, column := range []string{"protocol_code", "protocol_version"} {
		var exists int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM information_schema.columns
			 WHERE table_schema = 'juhe_business' AND table_name = 'accounts' AND column_name = $1`, column).
			Scan(&exists); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE juhe_business.accounts DROP COLUMN IF EXISTS `+column); err != nil {
			return upgradepipeline.Detail{"renamedTypeColumn": renamed, "droppedColumns": droppedColumns, "failedColumn": column}, err
		}
		droppedColumns += exists
	}

	// (3) 两旧表退役（families 先删满足复合外键依赖；IF EXISTS 幂等）。
	droppedTables := 0
	for _, table := range []string{"protocol_endpoint_families", "protocols"} {
		var exists int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM information_schema.tables WHERE table_schema = 'juhe_business' AND table_name = $1`, table).
			Scan(&exists); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS juhe_business.`+table); err != nil {
			return upgradepipeline.Detail{"renamedTypeColumn": renamed, "droppedColumns": droppedColumns, "droppedTables": droppedTables, "failedTable": table}, err
		}
		droppedTables += exists
	}

	// (4) fresh DDL 单源补建六条引用 account_type 的索引（加法相的列守卫 DO 块
	// 在旧形状库上会跳过它们；RENAME 后同名旧索引已被 PG 自动改写列引用，
	// IF NOT EXISTS 对其 no-op，仅补建历史上缺失的索引，保证形状摘要与 fresh
	// 相等）。 DO 块内含列守卫，此时列必已存在（(1) 完成重命名），创建臂生效。
	ensureIndexes := []string{
		"accounts-account-type-lookup-index",
		"accounts-system-account-type-lookup-index",
		"accounts-health-check-candidate-order-index",
		"accounts-cooldown-retest-candidate-order-index",
		"accounts-cooldown-retest-legacy-repair-order-index",
		"accounts-balance-auto-detect-due-index",
	}
	for _, source := range ensureIndexes {
		statement := schema.SchemaStatementSQLBySource(source)
		if statement == "" {
			return upgradepipeline.Detail{"renamedTypeColumn": renamed, "renamedNotNullConstraint": renamedNotNullConstraint, "droppedColumns": droppedColumns, "droppedTables": droppedTables},
				fmt.Errorf("fresh DDL 清单缺少 %s 语句", source)
		}
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return upgradepipeline.Detail{"renamedTypeColumn": renamed, "renamedNotNullConstraint": renamedNotNullConstraint, "droppedColumns": droppedColumns, "droppedTables": droppedTables},
				fmt.Errorf("补建 %s 失败: %w", source, err)
		}
	}

	// (5) fresh DDL 同文刷新可用性 dirty 触发器函数（ROW 比较改用
	// account_type、去掉 protocol 两列；CREATE OR REPLACE 幂等）。此处单源
	// fresh 成立：本步骤已先完成更名/删列，语句（形状自适应 DO 复合体）走
	// fresh 分支，行为与 fresh 原文等价；rev37 第 5 步走 rev37 时点冻结文本
	// schema.DirtyTriggersStatementLegacySQL；加法相旧形状库只走卸载分支
	// （见 pg_schema_dirty_triggers_shape.go）。
	dirtyTriggersStatement := schema.SchemaStatementSQLBySource("account-list-projection-pg-dirty-triggers")
	if dirtyTriggersStatement == "" {
		return upgradepipeline.Detail{"renamedTypeColumn": renamed, "droppedColumns": droppedColumns, "droppedTables": droppedTables},
			errors.New("fresh DDL 清单缺少 account-list-projection-pg-dirty-triggers 语句")
	}
	if _, err := tx.ExecContext(ctx, dirtyTriggersStatement); err != nil {
		return upgradepipeline.Detail{"renamedTypeColumn": renamed, "renamedNotNullConstraint": renamedNotNullConstraint, "droppedColumns": droppedColumns, "droppedTables": droppedTables},
			fmt.Errorf("刷新 account-list-projection dirty 触发器失败: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return upgradepipeline.Detail{"renamedTypeColumn": renamed, "renamedNotNullConstraint": renamedNotNullConstraint, "droppedColumns": droppedColumns, "droppedTables": droppedTables}, err
	}
	fmt.Fprintf(os.Stderr, "revision 38 目标 schema 收敛：type→account_type 重命名 %v（NOT NULL 约束 %v），DROP protocol 列 %d，DROP 旧表 %d，account_type 索引与 dirty 触发器已刷新\n",
		renamed, renamedNotNullConstraint, droppedColumns, droppedTables)
	return upgradepipeline.Detail{
		"renamedTypeColumn":        renamed,
		"renamedNotNullConstraint": renamedNotNullConstraint,
		"droppedColumns":           droppedColumns,
		"droppedTables":            droppedTables,
		"ensuredIndexes":           len(ensureIndexes),
		"alreadyRetired":           false,
	}, nil
}

// ---------- revision 39：账户类型维度与 OAuth 列退役 ----------
//
// PLAN-20261130T030430596Z（2026-11-30 用户裁决）：项目只保留 API Key 接入，
// OAuth / Google OAuth 账户整体退场，accounts.account_type 维度删除。单事务
// 步骤，Destructive=true、RequiredBeforeStartup=true（新二进制读写面不再有
// 类型/OAuth 列，expand 相跳过会在旧形状库上运行，必须 --phase=all 停写窗口
// 执行）。顺序固定：
//
//	Preflight（MarkRunning 之前、零写入）：accounts.account_type 非 'api_key'
//	  计数、OAuth 三列任一非空/非 0 计数、account_connections 引用
//	  glm_coding_openai_v1 计数全部为 0，任一非零即中止（不做静默迁移，DROP
//	  不可回滚）。
//	Apply（单事务）：
//	  1. 删除非 api_key 的 account_test_tasks 行、OAuth kind 的
//	     account_usage_snapshots 行、juhe_dataset.record_maintenance_jobs 中
//	     pending 的 account_usage_snapshot_upsert 行、system_settings 四个
//	     oauthAccessTokenRefresh* 键；
//	  2. TRUNCATE 两张可重建可用性投影缓存（projection_tags/index/projections
//	     同一语句，满足外键依赖）；
//	  3. DROP accounts 四列 account_type/oauth_type/
//	     oauth_access_token_expires_at/oauth_refresh_token_present、DROP
//	     account_test_tasks.account_type、DROP 两张投影表的 account_type 与
//	     access_type_sort_key；DROP idx_accounts_type_lookup /
//	     idx_accounts_system_account_type_lookup（不重建）；
//	  4. 以 fresh DDL 单源重建健康检查/冷却重测×2/余额自动探测四条部分索引
//	     （已去掉 account_type 谓词）；
//	  5. account_usage_snapshots.kind CHECK 收窄为 ('relay_balance')（先删退役
//	     kind 行，再重建同名约束）；
//	  6. 同事务执行形状自适应 dirty 触发器语句：account_type 已缺席 +
//	     health_check_supported_model_id 在位 → 第二臂安装
//	     schema.DirtyTriggersStatementRev39SQL（ROW 比较不再引用退役列），否则
//	     DROP 列后任何账户 UPDATE 都会因函数体引用旧列报 42703。
//
// fresh DDL 保留 revision 38 形状（accounts 四列、两枚类型索引）作为
// bootstrap：revision 38 的 Satisfied/Verify 依赖 account_type 列在位，fresh
// 库同样由本步骤收敛到目标形状。Satisfied/Verify 同源
// （accountTypeRetirementProblems：列/索引/CHECK/函数体 + 残留数据全部目标态）。
const (
	accountTypeRetirementStepID = "account-type-dimension-retirement"
	// accountTypeRetirementGLMCodingOpenAIPreset 是 2026-11-30 批已删除的 GLM
	// Coding OpenAI 档案（registry 不再登记）；存量连接行硬阻断，不做迁移。
	accountTypeRetirementGLMCodingOpenAIPreset = "glm_coding_openai_v1"
)

var (
	// accountTypeRetirementAccountColumns 是 accounts 上由 revision 39 DROP 的
	// 四列（account_type 为 revision 38 由 type 重命名而来）。
	accountTypeRetirementAccountColumns = []string{
		"account_type",
		"oauth_type",
		"oauth_access_token_expires_at",
		"oauth_refresh_token_present",
	}
	// accountTypeRetirementOAuthPredicates 是 OAuth 残留判定谓词（列缺席的
	// 旧/新形状按在位列动态拼接，缺列不参与判定）。
	accountTypeRetirementOAuthPredicates = []struct{ column, predicate string }{
		{"oauth_type", "oauth_type IS NOT NULL"},
		{"oauth_refresh_token_present", "oauth_refresh_token_present <> 0"},
		{"oauth_access_token_expires_at", "oauth_access_token_expires_at IS NOT NULL"},
	}
	// accountTypeRetirementProjectionColumns / ...IndexColumns 是两张可重建
	// 可用性投影缓存上的类型列（先 TRUNCATE 再 DROP，列只承载列表排序投影）。
	accountTypeRetirementProjectionColumns      = []string{"account_type"}
	accountTypeRetirementProjectionIndexColumns = []string{"account_type", "access_type_sort_key"}
	// accountTypeRetirementProjectionTables 按外键依赖反序排列：tags / index
	// 引用 projections，必须同一 TRUNCATE 语句处理。
	accountTypeRetirementProjectionTables = []string{
		"account_list_availability_projection_tags",
		"account_list_availability_projection_index",
		"account_list_availability_projections",
	}
	// accountTypeRetirementDroppedIndexes 是类型查找索引：目标形状不重建。
	accountTypeRetirementDroppedIndexes = []string{
		"idx_accounts_type_lookup",
		"idx_accounts_system_account_type_lookup",
	}
	// accountTypeRetirementRebuiltIndexes 是去掉 account_type 谓词后重建的
	// 四条部分索引（source 单源 fresh DDL，索引名与 fresh 一致）。
	accountTypeRetirementRebuiltIndexes = []struct{ source, index string }{
		{"accounts-health-check-candidate-order-index", "idx_accounts_health_check_candidate_order"},
		{"accounts-cooldown-retest-candidate-order-index", "idx_accounts_cooldown_retest_candidate_order"},
		{"accounts-cooldown-retest-legacy-repair-order-index", "idx_accounts_cooldown_retest_legacy_repair_order"},
		{"accounts-balance-auto-detect-due-index", "idx_accounts_balance_auto_detect_due"},
	}
	// accountTypeRetirementOAuthSettingsKeys 是 OAuth access token 刷新四键
	//（system_settings 中全部归属行删除，fresh seed 已同步移除）。
	accountTypeRetirementOAuthSettingsKeys = []string{
		"oauthAccessTokenRefreshIntervalSeconds",
		"oauthAccessTokenRefreshLeadSeconds",
		"oauthAccessTokenRefreshBatchSize",
		"oauthAccessTokenRefreshRetryBackoffSeconds",
	}
	// accountTypeRetirementRetiredSnapshotKinds 是随 OAuth 退场的三种用量快照
	// kind；目标词表只剩 relay_balance。
	accountTypeRetirementRetiredSnapshotKinds = []string{
		"openai_codex",
		"xai_grok",
		"anthropic_claude",
	}
)

// quotedSQLList 把包内固定 token 列表拼成 SQL IN 列表（单引号转义；无外部
// 输入面）。
func quotedSQLList(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = "'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	return strings.Join(quoted, ", ")
}

// pgIndexExists 探测 juhe_business 下的索引是否存在。
func pgIndexExists(ctx context.Context, dsn, schemaName, indexName string) (bool, error) {
	value, err := sqlScalar(ctx, dsn,
		`SELECT count(*) FROM pg_indexes WHERE schemaname = $1 AND indexname = $2`,
		schemaName, indexName)
	return value > 0, err
}

// accountTypeRetirementProblems 返回目标态偏差清单；空切片即达成。Satisfied
// 与 Verify 共用本函数（结构 + 数据残留），确保两处判据不漂移。
func accountTypeRetirementProblems(ctx context.Context, dsn string) ([]string, error) {
	problems := []string{}

	// 结构：accounts 四列、account_test_tasks.account_type、两张投影表类型列。
	for _, column := range accountTypeRetirementAccountColumns {
		present, err := columnExists(ctx, dsn, "juhe_business", "accounts", column)
		if err != nil {
			return nil, err
		}
		if present {
			problems = append(problems, "accounts."+column+" 列仍存在")
		}
	}
	present, err := columnExists(ctx, dsn, "juhe_business", "account_test_tasks", "account_type")
	if err != nil {
		return nil, err
	}
	if present {
		problems = append(problems, "account_test_tasks.account_type 列仍存在")
	}
	for _, column := range accountTypeRetirementProjectionColumns {
		present, err := columnExists(ctx, dsn, "juhe_business", "account_list_availability_projections", column)
		if err != nil {
			return nil, err
		}
		if present {
			problems = append(problems, "account_list_availability_projections."+column+" 列仍存在")
		}
	}
	for _, column := range accountTypeRetirementProjectionIndexColumns {
		present, err := columnExists(ctx, dsn, "juhe_business", "account_list_availability_projection_index", column)
		if err != nil {
			return nil, err
		}
		if present {
			problems = append(problems, "account_list_availability_projection_index."+column+" 列仍存在")
		}
	}

	// 结构：两枚类型查找索引缺席 + 四条重建索引在位。
	for _, index := range accountTypeRetirementDroppedIndexes {
		exists, err := pgIndexExists(ctx, dsn, "juhe_business", index)
		if err != nil {
			return nil, err
		}
		if exists {
			problems = append(problems, "索引 "+index+" 仍存在")
		}
	}
	for _, target := range accountTypeRetirementRebuiltIndexes {
		exists, err := pgIndexExists(ctx, dsn, "juhe_business", target.index)
		if err != nil {
			return nil, err
		}
		if !exists {
			problems = append(problems, "索引 "+target.index+" 缺失")
		}
	}

	// 结构：account_usage_snapshots.kind CHECK 只剩 relay_balance。表缺席
	//（空库）视为已达成，由 EnsurePostgres 建表时落最终 DDL。
	snapshotTableExists, err := tableExists(ctx, dsn, "juhe_stats", "account_usage_snapshots")
	if err != nil {
		return nil, err
	}
	if snapshotTableExists {
		retiredRows, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM juhe_stats.account_usage_snapshots WHERE kind IN (`+
				quotedSQLList(accountTypeRetirementRetiredSnapshotKinds)+`)`)
		if err != nil {
			return nil, err
		}
		if retiredRows > 0 {
			problems = append(problems, fmt.Sprintf("account_usage_snapshots 仍有 %d 行退役 kind", retiredRows))
		}
		retiredChecks, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM pg_constraint c
			 JOIN pg_class r ON r.oid = c.conrelid
			 JOIN pg_namespace n ON n.oid = r.relnamespace
			 WHERE n.nspname = 'juhe_stats' AND r.relname = 'account_usage_snapshots'
			   AND c.contype = 'c' AND (
			     pg_get_constraintdef(c.oid) LIKE '%openai_codex%'
			     OR pg_get_constraintdef(c.oid) LIKE '%xai_grok%'
			     OR pg_get_constraintdef(c.oid) LIKE '%anthropic_claude%')`)
		if err != nil {
			return nil, err
		}
		if retiredChecks > 0 {
			problems = append(problems, "account_usage_snapshots.kind CHECK 仍含退役 OAuth kind")
		}
		finalChecks, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM pg_constraint c
			 JOIN pg_class r ON r.oid = c.conrelid
			 JOIN pg_namespace n ON n.oid = r.relnamespace
			 WHERE n.nspname = 'juhe_stats' AND r.relname = 'account_usage_snapshots'
			   AND c.contype = 'c' AND pg_get_constraintdef(c.oid) LIKE '%relay_balance%'`)
		if err != nil {
			return nil, err
		}
		if finalChecks == 0 {
			problems = append(problems, "account_usage_snapshots.kind CHECK 未收窄为 relay_balance")
		}
	}

	// 结构：dirty 触发器函数体不得再引用退役列（缺失视为未安装，由 Apply
	// 的触发器语句补齐；此处只在函数存在且引用旧列时报偏差）。
	retiredTriggerRefs, err := sqlScalar(ctx, dsn,
		`SELECT count(*) FROM pg_proc p
		 JOIN pg_namespace n ON n.oid = p.pronamespace
		 WHERE n.nspname = 'juhe_business'
		   AND p.proname = 'account_list_availability_accounts_update_dirty_statement_trigger'
		   AND (p.prosrc LIKE '%account_type%' OR p.prosrc LIKE '%oauth_type%')`)
	if err != nil {
		return nil, err
	}
	if retiredTriggerRefs > 0 {
		problems = append(problems, "可用性 dirty 触发器函数仍引用 account_type/oauth_type")
	}

	// 数据残留：非 API Key 账户、OAuth 三列、GLM Coding OpenAI 连接行。
	accountTypePresent, err := columnExists(ctx, dsn, "juhe_business", "accounts", "account_type")
	if err != nil {
		return nil, err
	}
	if accountTypePresent {
		value, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM juhe_business.accounts WHERE account_type <> 'api_key'`)
		if err != nil {
			return nil, err
		}
		if value > 0 {
			problems = append(problems, fmt.Sprintf("accounts 仍有 %d 行 account_type <> 'api_key'", value))
		}
	}
	oauthPredicates := []string{}
	for _, item := range accountTypeRetirementOAuthPredicates {
		present, err := columnExists(ctx, dsn, "juhe_business", "accounts", item.column)
		if err != nil {
			return nil, err
		}
		if present {
			oauthPredicates = append(oauthPredicates, item.predicate)
		}
	}
	if len(oauthPredicates) > 0 {
		value, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM juhe_business.accounts WHERE `+strings.Join(oauthPredicates, " OR "))
		if err != nil {
			return nil, err
		}
		if value > 0 {
			problems = append(problems, fmt.Sprintf("accounts 仍有 %d 行 OAuth 残留", value))
		}
	}
	connectionsTableExists, err := tableExists(ctx, dsn, "juhe_business", "account_connections")
	if err != nil {
		return nil, err
	}
	if connectionsTableExists {
		value, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM juhe_business.account_connections WHERE connection_preset_code = $1`,
			accountTypeRetirementGLMCodingOpenAIPreset)
		if err != nil {
			return nil, err
		}
		if value > 0 {
			problems = append(problems, fmt.Sprintf("account_connections 仍有 %d 行 glm_coding_openai_v1", value))
		}
	}

	// 数据残留：OAuth 刷新设置键、pending 快照 upsert 队列行。
	settingsTableExists, err := tableExists(ctx, dsn, "juhe_business", "system_settings")
	if err != nil {
		return nil, err
	}
	if settingsTableExists {
		value, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM juhe_business.system_settings WHERE key IN (`+
				quotedSQLList(accountTypeRetirementOAuthSettingsKeys)+`)`)
		if err != nil {
			return nil, err
		}
		if value > 0 {
			problems = append(problems, fmt.Sprintf("system_settings 仍有 %d 行 oauthAccessTokenRefresh* 键", value))
		}
	}
	maintenanceTableExists, err := tableExists(ctx, dsn, "juhe_dataset", "record_maintenance_jobs")
	if err != nil {
		return nil, err
	}
	if maintenanceTableExists {
		// status 列是 T207 C1 队列语义列；极旧库可能尚未补列，此时表内所有
		// 行都等价于 pending，不做过滤。
		pendingFilter := ""
		statusColumnPresent, err := columnExists(ctx, dsn, "juhe_dataset", "record_maintenance_jobs", "status")
		if err != nil {
			return nil, err
		}
		if statusColumnPresent {
			pendingFilter = " AND status = 'pending'"
		}
		value, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM juhe_dataset.record_maintenance_jobs WHERE type = 'account_usage_snapshot_upsert'`+pendingFilter)
		if err != nil {
			return nil, err
		}
		if value > 0 {
			problems = append(problems, fmt.Sprintf("record_maintenance_jobs 仍有 %d 行 pending account_usage_snapshot_upsert", value))
		}
	}
	return problems, nil
}

func accountTypeRetirementSatisfied(ctx context.Context, dsn string) (bool, error) {
	problems, err := accountTypeRetirementProblems(ctx, dsn)
	if err != nil {
		return false, err
	}
	return len(problems) == 0, nil
}

// accountTypeRetirementPreflight 只读硬校验（零写入）：任一非零即中止，且不
// 进入 MarkRunning。列缺席（空库/已升级库）不参与判定。
func accountTypeRetirementPreflight(ctx context.Context, dsn string) error {
	violations := []string{}

	accountTypePresent, err := columnExists(ctx, dsn, "juhe_business", "accounts", "account_type")
	if err != nil {
		return err
	}
	if accountTypePresent {
		value, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM juhe_business.accounts WHERE account_type <> 'api_key'`)
		if err != nil {
			return err
		}
		if value > 0 {
			violations = append(violations, fmt.Sprintf("accounts.account_type <> 'api_key' 计数=%d", value))
		}
	}
	oauthPredicates := []string{}
	for _, item := range accountTypeRetirementOAuthPredicates {
		present, err := columnExists(ctx, dsn, "juhe_business", "accounts", item.column)
		if err != nil {
			return err
		}
		if present {
			oauthPredicates = append(oauthPredicates, item.predicate)
		}
	}
	if len(oauthPredicates) > 0 {
		value, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM juhe_business.accounts WHERE `+strings.Join(oauthPredicates, " OR "))
		if err != nil {
			return err
		}
		if value > 0 {
			violations = append(violations, fmt.Sprintf("accounts OAuth 三列残留计数=%d", value))
		}
	}
	connectionsTableExists, err := tableExists(ctx, dsn, "juhe_business", "account_connections")
	if err != nil {
		return err
	}
	if connectionsTableExists {
		value, err := sqlScalar(ctx, dsn,
			`SELECT count(*) FROM juhe_business.account_connections WHERE connection_preset_code = $1`,
			accountTypeRetirementGLMCodingOpenAIPreset)
		if err != nil {
			return err
		}
		if value > 0 {
			violations = append(violations, fmt.Sprintf("account_connections.connection_preset_code = 'glm_coding_openai_v1' 计数=%d", value))
		}
	}
	if len(violations) > 0 {
		return fmt.Errorf("revision 39 预检未通过（未写账本、零写入，须人工处置后重跑）：%s", strings.Join(violations, "；"))
	}
	return nil
}

// execCountTx 执行写语句并返回受影响行数；关系/schema 不存在（42P01/3F000）
// 按 0 行处理（空库或运行时表尚未建立）。语句在 SAVEPOINT 内执行：Postgres
// 的语句一旦报错整个事务即进入 aborted 态，仅忽略 Go 侧错误会让后续语句全部
// 以 25P02 失败，必须显式回滚到保存点才能继续事务。
func execCountTx(ctx context.Context, tx *sql.Tx, statement string) (int, error) {
	if _, err := tx.ExecContext(ctx, `SAVEPOINT exec_count_tx`); err != nil {
		return 0, err
	}
	result, err := tx.ExecContext(ctx, statement)
	if err != nil {
		if isUndefinedRelationOrSchema(err) {
			if _, rollbackErr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT exec_count_tx`); rollbackErr != nil {
				return 0, rollbackErr
			}
			return 0, nil
		}
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT exec_count_tx`); err != nil {
		return 0, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(affected), nil
}

// snapshotKindConstraintNames 返回 account_usage_snapshots 上引用 kind 的 CHECK
// 约束名（同名/异名都覆盖，重命名场景不遗漏）。
func snapshotKindConstraintNames(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT c.conname FROM pg_constraint c
		 JOIN pg_class r ON r.oid = c.conrelid
		 JOIN pg_namespace n ON n.oid = r.relnamespace
		 WHERE n.nspname = 'juhe_stats' AND r.relname = 'account_usage_snapshots'
		   AND c.contype = 'c' AND pg_get_constraintdef(c.oid) LIKE '%kind%'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// applyAccountTypeDimensionRetirement 在单事务内完成 revision 39 的全部数据
// 清理与结构收敛；中断即整体回滚，重跑幂等。
func applyAccountTypeDimensionRetirement(ctx context.Context, dsn string) (upgradepipeline.Detail, error) {
	problems, err := accountTypeRetirementProblems(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if len(problems) == 0 {
		return upgradepipeline.Detail{"alreadyRetired": true}, nil
	}

	// 事务外先固化形状元数据（避免在持有 DDL 锁的事务内另开连接探测）。
	testTaskColumnPresent, err := columnExists(ctx, dsn, "juhe_business", "account_test_tasks", "account_type")
	if err != nil {
		return nil, err
	}
	snapshotTableExists, err := tableExists(ctx, dsn, "juhe_stats", "account_usage_snapshots")
	if err != nil {
		return nil, err
	}
	settingsTableExists, err := tableExists(ctx, dsn, "juhe_business", "system_settings")
	if err != nil {
		return nil, err
	}
	maintenanceTableExists, err := tableExists(ctx, dsn, "juhe_dataset", "record_maintenance_jobs")
	if err != nil {
		return nil, err
	}
	maintenancePendingFilter := ""
	if maintenanceTableExists {
		statusColumnPresent, err := columnExists(ctx, dsn, "juhe_dataset", "record_maintenance_jobs", "status")
		if err != nil {
			return nil, err
		}
		if statusColumnPresent {
			maintenancePendingFilter = " AND status = 'pending'"
		}
	}
	truncateTables := []string{}
	for _, table := range accountTypeRetirementProjectionTables {
		exists, err := tableExists(ctx, dsn, "juhe_business", table)
		if err != nil {
			return nil, err
		}
		if exists {
			truncateTables = append(truncateTables, "juhe_business."+table)
		}
	}
	droppedIndexExistence := make([]bool, len(accountTypeRetirementDroppedIndexes))
	for index, name := range accountTypeRetirementDroppedIndexes {
		existed, err := pgIndexExists(ctx, dsn, "juhe_business", name)
		if err != nil {
			return nil, err
		}
		droppedIndexExistence[index] = existed
	}
	type columnTarget struct {
		table, column string
		existed       bool
	}
	columnTargets := []columnTarget{}
	appendColumnTargets := func(table string, columns []string) error {
		for _, column := range columns {
			existed, err := columnExists(ctx, dsn, "juhe_business", table, column)
			if err != nil {
				return err
			}
			columnTargets = append(columnTargets, columnTarget{table: table, column: column, existed: existed})
		}
		return nil
	}
	if err := appendColumnTargets("accounts", accountTypeRetirementAccountColumns); err != nil {
		return nil, err
	}
	columnTargets = append(columnTargets, columnTarget{table: "account_test_tasks", column: "account_type", existed: testTaskColumnPresent})
	if err := appendColumnTargets("account_list_availability_projections", accountTypeRetirementProjectionColumns); err != nil {
		return nil, err
	}
	if err := appendColumnTargets("account_list_availability_projection_index", accountTypeRetirementProjectionIndexColumns); err != nil {
		return nil, err
	}

	db, err := openPG(dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// fresh DDL 的函数/触发器/索引语句按 schema 内未限定名书写，迁移事务必须
	// 复现 EnsurePostgres 的 search_path 前置（revision 38 同款）。
	if _, err := tx.ExecContext(ctx, `SET LOCAL search_path TO juhe_business, public`); err != nil {
		return nil, fmt.Errorf("设置 search_path 失败: %w", err)
	}

	detail := upgradepipeline.Detail{"alreadyRetired": false}

	// (1) 数据残留清理（必须在 DROP 列与收窄 CHECK 之前）。
	if testTaskColumnPresent {
		deleted, err := execCountTx(ctx, tx,
			`DELETE FROM juhe_business.account_test_tasks WHERE account_type IS NOT NULL AND account_type <> 'api_key'`)
		if err != nil {
			return nil, fmt.Errorf("删除非 API Key 账户测试任务失败: %w", err)
		}
		detail["deletedTestTasks"] = deleted
	}
	if snapshotTableExists {
		deleted, err := execCountTx(ctx, tx,
			`DELETE FROM juhe_stats.account_usage_snapshots WHERE kind IN (`+
				quotedSQLList(accountTypeRetirementRetiredSnapshotKinds)+`)`)
		if err != nil {
			return nil, fmt.Errorf("删除 OAuth 用量快照失败: %w", err)
		}
		detail["deletedSnapshotRows"] = deleted
	}
	if maintenanceTableExists {
		deletedJobs, err := execCountTx(ctx, tx,
			`DELETE FROM juhe_dataset.record_maintenance_jobs WHERE type = 'account_usage_snapshot_upsert'`+maintenancePendingFilter)
		if err != nil {
			return nil, fmt.Errorf("删除 pending 快照维护队列失败: %w", err)
		}
		detail["deletedMaintenanceJobs"] = deletedJobs
	}
	if settingsTableExists {
		deleted, err := execCountTx(ctx, tx,
			`DELETE FROM juhe_business.system_settings WHERE key IN (`+
				quotedSQLList(accountTypeRetirementOAuthSettingsKeys)+`)`)
		if err != nil {
			return nil, fmt.Errorf("删除 OAuth 刷新设置键失败: %w", err)
		}
		detail["deletedSettings"] = deleted
	}

	// (2) 清空可重建可用性投影缓存（同语句覆盖外键依赖）。
	if len(truncateTables) > 0 {
		if _, err := tx.ExecContext(ctx, `TRUNCATE TABLE `+strings.Join(truncateTables, ", ")); err != nil {
			return nil, fmt.Errorf("清空可用性投影缓存失败: %w", err)
		}
	}
	detail["truncatedProjectionTables"] = len(truncateTables)

	// (3) DROP 两枚类型查找索引（不重建）与账户类型列。
	droppedIndexes := 0
	for index, name := range accountTypeRetirementDroppedIndexes {
		if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS juhe_business.`+name); err != nil {
			return nil, fmt.Errorf("DROP INDEX %s 失败: %w", name, err)
		}
		if droppedIndexExistence[index] {
			droppedIndexes++
		}
	}
	detail["droppedIndexes"] = droppedIndexes
	droppedColumns := 0
	for _, target := range columnTargets {
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE juhe_business.`+target.table+` DROP COLUMN IF EXISTS `+target.column); err != nil {
			return nil, fmt.Errorf("DROP COLUMN %s.%s 失败: %w", target.table, target.column, err)
		}
		if target.existed {
			droppedColumns++
		}
	}
	detail["droppedColumns"] = droppedColumns

	// (4) 以 fresh DDL 单源重建四条去掉 account_type 谓词的部分索引。
	for _, target := range accountTypeRetirementRebuiltIndexes {
		if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS juhe_business.`+target.index); err != nil {
			return nil, fmt.Errorf("DROP INDEX %s 失败: %w", target.index, err)
		}
		statement := schema.SchemaStatementSQLBySource(target.source)
		if statement == "" {
			return nil, fmt.Errorf("fresh DDL 清单缺少 %s 语句", target.source)
		}
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return nil, fmt.Errorf("重建 %s 失败: %w", target.index, err)
		}
	}
	detail["rebuiltIndexes"] = len(accountTypeRetirementRebuiltIndexes)

	// (5) account_usage_snapshots.kind CHECK 收窄为 relay_balance（先删引用
	// kind 的旧 CHECK，再以 fresh 同名约束重建；表缺席时跳过）。
	if snapshotTableExists {
		names, err := snapshotKindConstraintNames(ctx, tx)
		if err != nil {
			return nil, fmt.Errorf("读取 account_usage_snapshots kind CHECK 失败: %w", err)
		}
		for _, name := range names {
			quoted := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
			if _, err := tx.ExecContext(ctx,
				`ALTER TABLE juhe_stats.account_usage_snapshots DROP CONSTRAINT IF EXISTS `+quoted); err != nil {
				return nil, fmt.Errorf("DROP 旧 kind CHECK %s 失败: %w", name, err)
			}
		}
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE juhe_stats.account_usage_snapshots
			 ADD CONSTRAINT account_usage_snapshots_kind_check CHECK (kind IN ('relay_balance'))`); err != nil {
			return nil, fmt.Errorf("重建 account_usage_snapshots_kind_check 失败: %w", err)
		}
		detail["kindCheckRebuilt"] = true
	}

	// (6) 同事务替换可用性 dirty 触发器函数为 rev39 最终文本（DROP 列后旧函数
	// 体引用退役列会让下一次账户 UPDATE 报 42703）。
	triggerStatement := schema.SchemaStatementSQLBySource("account-list-projection-pg-dirty-triggers")
	if triggerStatement == "" {
		return nil, errors.New("fresh DDL 清单缺少 account-list-projection-pg-dirty-triggers 语句")
	}
	if _, err := tx.ExecContext(ctx, triggerStatement); err != nil {
		return nil, fmt.Errorf("刷新 account-list-projection dirty 触发器失败: %w", err)
	}
	detail["dirtyTriggersRefreshed"] = true

	if err := tx.Commit(); err != nil {
		return detail, err
	}
	fmt.Fprintf(os.Stderr, "revision 39 账户类型维度退役：删除测试任务 %v、OAuth 快照 %v、维护队列 %v、设置 %v；清空投影缓存 %d 表；DROP 索引 %d / 列 %d；重建部分索引 %d；kind CHECK 收窄 %v；dirty 触发器已刷新\n",
		detail["deletedTestTasks"], detail["deletedSnapshotRows"], detail["deletedMaintenanceJobs"], detail["deletedSettings"],
		detail["truncatedProjectionTables"], detail["droppedIndexes"], detail["droppedColumns"], detail["rebuiltIndexes"], snapshotTableExists)
	return detail, nil
}

// verifyAccountTypeDimensionRetirement 逐项给出可归因偏差（与 Satisfied 同源）。
func verifyAccountTypeDimensionRetirement(ctx context.Context, dsn string) error {
	problems, err := accountTypeRetirementProblems(ctx, dsn)
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("revision 39 账户类型维度退役核验未通过：%s", strings.Join(problems, "；"))
	}
	return nil
}

// ---------- revision 40：账户协议面锁定加法列 ----------
//
// 账户协议面选择改造（PLAN-20261130T145141056129Z，2026-11-30 用户裁决）：
// 创建账户时可锁定单一协议面（chat_completions / responses / messages /
// generate_content），落 accounts.protocol_face；NULL = 不锁定（承接 preset
// 声明的全部面）。纯加法 DDL：不迁数据、不回填（存量行保持 NULL，行为与当前
// 一致）；非破坏性、可在线执行（ADD COLUMN 无默认值且可空，PG 元数据级
// 变更），旧二进制把 NULL 读作全部面，回滚 = 二进制级。fresh 建表已内联同列
// 同 CHECK，ensure-schema 加法相亦含同文守卫 ALTER
// （account-protocol-face-pg-column）；本步骤覆盖只跑 upgrade、或守卫 ALTER
// 命中列已存在但约束缺失的库。
const (
	accountProtocolFaceStepID = "account-protocol-face"
	// accountProtocolFaceConstraint 与 fresh 建表内联列级 CHECK 的 PG 自动名
	// （accounts_protocol_face_check）同文同名——fresh 与迁移库的形状指纹
	// （pg_constraint conname + pg_get_constraintdef）必须一致，不得改名。
	accountProtocolFaceConstraint = "accounts_protocol_face_check"
)

// accountProtocolFaceDDL 是 revision 40 的幂等结构收敛语句：accounts 表存在
// 时补 protocol_face 列（可空、无默认，存量行保持 NULL）与具名 CHECK（NULL
// 放行，非空值限定 chat 域四面词表）。列/约束均先探测后补，重复执行零写入；
// fresh 库两个分支自然跳过。
const accountProtocolFaceDDL = `DO $$
BEGIN
  IF to_regclass('juhe_business.accounts') IS NOT NULL THEN
    IF NOT EXISTS (
      SELECT 1 FROM information_schema.columns
      WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
        AND column_name = 'protocol_face'
    ) THEN
      ALTER TABLE juhe_business.accounts ADD COLUMN IF NOT EXISTS protocol_face text;
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'accounts'
        AND c.conname = 'accounts_protocol_face_check'
    ) THEN
      EXECUTE 'ALTER TABLE juhe_business.accounts ADD CONSTRAINT accounts_protocol_face_check CHECK (protocol_face IN (''chat_completions'', ''responses'', ''messages'', ''generate_content''))';
    END IF;
  END IF;
END
$$`

// accountProtocolFaceConstraintPresent 判定具名 CHECK 在位（Satisfied / Verify /
// Apply 预判同一来源）。
func accountProtocolFaceConstraintPresent(ctx context.Context, dsn string) (bool, error) {
	value, err := sqlScalar(ctx, dsn,
		`SELECT count(*) FROM pg_constraint AS c
		 JOIN pg_class AS relation ON relation.oid = c.conrelid
		 JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		 WHERE namespace.nspname = 'juhe_business'
		   AND relation.relname = 'accounts'
		   AND c.contype = 'c'
		   AND c.conname = $1`, accountProtocolFaceConstraint)
	return value > 0, err
}

func accountProtocolFaceSatisfied(ctx context.Context, dsn string) (bool, error) {
	present, err := columnExists(ctx, dsn, "juhe_business", "accounts", "protocol_face")
	if err != nil || !present {
		return false, err
	}
	return accountProtocolFaceConstraintPresent(ctx, dsn)
}

// applyAccountProtocolFace 幂等补列 + 补具名 CHECK（单条 DO 语句原子执行）。
func applyAccountProtocolFace(ctx context.Context, dsn string) (upgradepipeline.Detail, error) {
	present, err := columnExists(ctx, dsn, "juhe_business", "accounts", "protocol_face")
	if err != nil {
		return nil, err
	}
	constraintPresent, err := accountProtocolFaceConstraintPresent(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if present && constraintPresent {
		return upgradepipeline.Detail{"alreadyApplied": true}, nil
	}
	db, err := openPG(dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, accountProtocolFaceDDL); err != nil {
		return nil, fmt.Errorf("补 accounts.protocol_face 失败: %w", err)
	}
	return upgradepipeline.Detail{"columnAdded": !present, "constraintAdded": !constraintPresent}, nil
}

// verifyAccountProtocolFace 逐项给出可归因偏差（与 Satisfied 同源）。
func verifyAccountProtocolFace(ctx context.Context, dsn string) error {
	present, err := columnExists(ctx, dsn, "juhe_business", "accounts", "protocol_face")
	if err != nil {
		return err
	}
	if !present {
		return errors.New("revision 40 协议面锁定未收敛：accounts.protocol_face 列缺失")
	}
	constraintPresent, err := accountProtocolFaceConstraintPresent(ctx, dsn)
	if err != nil {
		return err
	}
	if !constraintPresent {
		return fmt.Errorf("revision 40 协议面锁定未收敛：accounts 缺 CHECK 约束 %s", accountProtocolFaceConstraint)
	}
	return nil
}

// ---------- revision 41：账户协议单选（protocol_face 全表必填） ----------
//
// 账户协议单选与协议全名（PLAN-20261201T020000000Z，2026-12-01 用户裁决）：
// accounts.protocol_face 全表 NOT NULL（4 个 chat 协议面 + 5 个域名面）。
// revision 41 原始语义（一个账户恰好一个协议，mode 与凭据影子收窄为面能力
// 集）已于 2026-12-01 在存量库执行完毕；2026-12-02 revision 42 起 protocol_face
// 是「测试协议」、账户可在同一 preset 声明面内保留多个协议面的 mode 并集，
// 本步骤的现行终态为：连接 mode 全部在 preset 词表内（Apply 只删词表外 mode、
// 补齐测试协议面能力集，不收窄多协议面声明）、非实例 chat 行测试协议属于连接
// mode 派生的支持协议集合、凭据影子落在「测试协议面能力集 ⊆ 影子 ⊆ 已声明
// mode」区间（运行时连接整替换与不带连接整替换的凭据/Base URL 变更两种写法
// 都合法）、检查
// 形态属于测试协议面能力集；授权实例行的 protocol_face 与检查形态是开通时
// 拷贝、不随来源回写，不要求仍属于来源当前支持协议集合。
// Destructive=true：face 回填、mode 清洗与 SET NOT NULL 不可回滚（旧二进制把
// NULL 读作全部面、不认识五域 face 词表）；RequiredBeforeStartup=true：新二进制
// 写链必填 face，旧二进制写 NULL 会被 NOT NULL 拒绝，expand blocked，必须
// --phase=all 停写窗口执行，执行前必须完成可恢复备份。Preflight 对全部账户
// （含软删除行）零写入硬校验：无法推导 face（无连接/多连接歧义/preset 不在
// registry）、授权实例来源缺失或成环、face 词表外脏值、chat 行凭据解密失败、
// 面能力集为空均阻断并给出脱敏失败清单。Satisfied = 列存在 + NOT NULL + 具名
// 九值约束 + 全表无 NULL；Verify 再逐 chat 账户复核上述数据终态（每次升级
// postflight 都执行）。fresh 库建表即目标形状（accounts 表缺席视为 satisfied，
// 与 rev40 的空库 adopt 同口径）。
const accountSingleProtocolStepID = "account-single-protocol"

// accountSingleProtocolDetail 把执行器报告映射为账本 detail（计数 + 失败数；
// 失败明细只进错误文案，不含凭据）。
func accountSingleProtocolDetail(report accountsingleprotocol.Report) upgradepipeline.Detail {
	return upgradepipeline.Detail{
		"scannedAccounts":            report.ScannedAccounts,
		"facesBackfilled":            report.FacesBackfilled,
		"instanceInherited":          report.InstanceInherited,
		"modeRowsDeleted":            report.ModeRowsDeleted,
		"modeRowsInserted":           report.ModeRowsInserted,
		"credentialShadowsRewritten": report.CredentialShadowsRewritten,
		"healthCheckModesMoved":      report.HealthCheckModesMoved,
		"constraintRebuilt":          report.ConstraintRebuilt,
		"notNullSet":                 report.NotNullSet,
		"failures":                   len(report.Failures),
	}
}

// accountSingleProtocolSatisfied 判定终态（ImplVersion 2 起与 Verify 同判据：
// 结构 + 逐账户复核全部通过；漂移库不短路 adopt，由重跑 Apply 自愈；fresh
// 空库视为满足）。
func accountSingleProtocolSatisfied(ctx context.Context, dsn, secret string) (bool, error) {
	db, err := openPG(dsn)
	if err != nil {
		return false, err
	}
	defer db.Close()
	return accountsingleprotocol.Satisfied(ctx, db, accountsingleprotocol.Options{Secret: secret})
}

// accountSingleProtocolPreflight 只读硬校验（零写入，fail-closed）。
func accountSingleProtocolPreflight(ctx context.Context, dsn, secret string) error {
	db, err := openPG(dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	return accountsingleprotocol.Preflight(ctx, db, accountsingleprotocol.Options{Secret: secret})
}

// applyAccountSingleProtocol 单事务完成 face 回填、mode 词表清洗与测试协议能力
// 集补齐、越界凭据影子改写、检查形态回落与 DDL 收敛；任一失败整体回滚并返回
// 失败清单摘要。
func applyAccountSingleProtocol(ctx context.Context, dsn, secret string) (upgradepipeline.Detail, error) {
	db, err := openPG(dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	report, err := accountsingleprotocol.Apply(ctx, db, accountsingleprotocol.Options{Secret: secret})
	detail := accountSingleProtocolDetail(report)
	if err != nil {
		return detail, err
	}
	fmt.Fprintf(os.Stderr, "revision 41 账户协议单选：扫描 %d 个账户、回填 face %d（实例继承 %d）、删除词表外 mode %d / 补齐测试协议 mode %d、改写凭据影子 %d、检查形态回落 %d、重建约束 %t、SET NOT NULL %t\n",
		report.ScannedAccounts, report.FacesBackfilled, report.InstanceInherited,
		report.ModeRowsDeleted, report.ModeRowsInserted, report.CredentialShadowsRewritten,
		report.HealthCheckModesMoved, report.ConstraintRebuilt, report.NotNullSet)
	return detail, nil
}

// verifyAccountSingleProtocol 逐项给出可归因偏差（结构 + 数据复核，零写入）。
func verifyAccountSingleProtocol(ctx context.Context, dsn, secret string) error {
	db, err := openPG(dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	return accountsingleprotocol.Verify(ctx, db, accountsingleprotocol.Options{Secret: secret})
}

// ---------- revision 42：通用中转供应商种子（vendors.generic） ----------
//
// 账户去供应商化与多协议支持（PLAN-20261201T173717314Z，2026-12-02 用户
// 裁决）：管理面新建账户缺省使用 generic 通用中转供应商，vendors 必须存在
// 该行（当时满足 accounts.vendor_code 外键，该外键已随 revision 45 删列退役；
// 现行为模型/目录域供应商词表与读取面）。纯幂等种子步骤：无表结构变更、
// 不迁数据，可在线执行；Satisfied = generic 行存在且启用，Apply = 按 code
// 恢复式 upsert（重复执行写等值结果），Verify 与 Satisfied 同源。fresh 库由
// pgSeedProviders 直接种入，空表/空 schema 在 Satisfied 中按未满足处理，由
// Apply 在建表后补种。
const genericVendorSeedStepID = "generic-vendor-seed"

const genericVendorSeedUpsert = `
        INSERT INTO "juhe_business"."vendors" (
          id, code, name, description, enabled, created_at, updated_at
        ) VALUES ('generic', 'generic', '通用中转',
          '通用中转供应商：用户自填 Base URL 与 API Key，按所选协议族（OpenAI / Anthropic / Gemini）承接对话与 OpenAI 兼容媒体能力',
          1, $1, $1)
        ON CONFLICT (code) DO UPDATE SET
          name = EXCLUDED.name,
          description = EXCLUDED.description,
          enabled = EXCLUDED.enabled,
          updated_at = EXCLUDED.updated_at
      `

// genericVendorSeedPresent 判定 vendors.generic 行存在且启用（Satisfied /
// Verify 同源；fresh 空 schema 经 sqlScalar 按 0 行处理）。
func genericVendorSeedPresent(ctx context.Context, dsn string) (bool, error) {
	count, err := sqlScalar(ctx, dsn,
		`SELECT count(*) FROM juhe_business.vendors WHERE code = 'generic' AND enabled = 1`)
	return count > 0, err
}

func genericVendorSeedSatisfied(ctx context.Context, dsn string) (bool, error) {
	return genericVendorSeedPresent(ctx, dsn)
}

// applyGenericVendorSeed 幂等 upsert generic vendor 行。
func applyGenericVendorSeed(ctx context.Context, dsn string) (upgradepipeline.Detail, error) {
	db, err := openPG(dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	now := time.Now().UTC()
	result, err := db.ExecContext(ctx, genericVendorSeedUpsert, now)
	if err != nil {
		return nil, fmt.Errorf("写入 vendors.generic 失败: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	return upgradepipeline.Detail{"rowsAffected": affected}, nil
}

// verifyGenericVendorSeed 复核 generic 行存在且启用。
func verifyGenericVendorSeed(ctx context.Context, dsn string) error {
	present, err := genericVendorSeedPresent(ctx, dsn)
	if err != nil {
		return err
	}
	if !present {
		return errors.New("revision 42 通用中转供应商种子未收敛：vendors 缺少启用的 generic 行")
	}
	return nil
}

// ---------- revision 45：accounts.vendor_code 退役 ----------
//
// 账户列表模型系列筛选与 vendor_code 退役设计（2026-12-08 用户裁决）：账户
// 维度供应商彻底下掉，accounts.vendor_code 列、CHECK
// accounts_vendor_driver_consistency_check 与 vendor_code→vendors 外键随本
// revision 删除；连接身份唯一载体为 connection_driver_code（历史 CHECK 强制
// 两者恒等，删列零语义变化、零数据迁移）。Destructive=true +
// RequiredBeforeStartup=true（新写链不再写 vendor_code，CHECK 未删时新二进制
// INSERT 必失败；旧二进制在删列后因 contracts
// business-postgres-gateway-v32 清单 fail-fast——两向都强制先 upgrade 后换
// 二进制，必须 --phase=all 停写窗口执行并先完成可恢复备份）。Apply 单事务：
// DROP CHECK → DROP COLUMN（FK 随列删）→ 以 fresh 单源重装
// account-list-projection dirty 触发器组（DROP 列后旧函数体 ROW() 比较引用
// vendor_code 会让下一次账户 UPDATE 报 42703，rev39 同款；形状自适应语句按
// 删列后形状安装 rev45 臂文本）。全部语句 IF EXISTS / CREATE OR REPLACE
// 幂等，重复执行零变化。fresh 库建表即终态形状（无该列），空 schema 在
// Satisfied 中按未满足处理，由 Apply 在建表后执行（revision 42 双轨措辞）。
const accountsVendorCodeDropStepID = "accounts-vendor-code-drop"

// accountsVendorCodeDropSatisfied 判定 accounts.vendor_code 列不存在
// （Satisfied / Verify 同源的结构判据之一；fresh 空库表缺席按未满足处理）。
func accountsVendorCodeDropSatisfied(ctx context.Context, dsn string) (bool, error) {
	tablePresent, err := tableExists(ctx, dsn, "juhe_business", "accounts")
	if err != nil {
		return false, err
	}
	if !tablePresent {
		return false, nil
	}
	present, err := columnExists(ctx, dsn, "juhe_business", "accounts", "vendor_code")
	return !present, err
}

// applyAccountsVendorCodeDrop 在单事务内完成 revision 45 的全部结构收敛；
// 中断即整体回滚，重跑幂等。
func applyAccountsVendorCodeDrop(ctx context.Context, dsn string) (upgradepipeline.Detail, error) {
	db, err := openPG(dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// fresh DDL 的函数/触发器语句按 schema 内未限定名书写，迁移事务必须
	// 复现 EnsurePostgres 的 search_path 前置（revision 39 同款）。
	if _, err := tx.ExecContext(ctx, `SET LOCAL search_path TO juhe_business, public`); err != nil {
		return nil, fmt.Errorf("设置 search_path 失败: %w", err)
	}

	detail := upgradepipeline.Detail{}
	if _, err := tx.ExecContext(ctx,
		`ALTER TABLE juhe_business.accounts DROP CONSTRAINT IF EXISTS accounts_vendor_driver_consistency_check`); err != nil {
		return nil, fmt.Errorf("DROP CONSTRAINT accounts_vendor_driver_consistency_check 失败: %w", err)
	}
	detail["consistencyCheckDropped"] = true
	// FK vendor_code→vendors 随列删（PG DROP COLUMN 自动级联列上约束）。
	if _, err := tx.ExecContext(ctx,
		`ALTER TABLE juhe_business.accounts DROP COLUMN IF EXISTS vendor_code`); err != nil {
		return nil, fmt.Errorf("DROP COLUMN accounts.vendor_code 失败: %w", err)
	}
	detail["vendorCodeColumnDropped"] = true

	// 同事务重装可用性 dirty 触发器组（fresh 单源整段语句）：形状自适应
	// DO 块按「vendor_code 缺席」分支安装 rev45 臂文本。
	triggerStatement := schema.SchemaStatementSQLBySource("account-list-projection-pg-dirty-triggers")
	if triggerStatement == "" {
		return nil, errors.New("fresh DDL 清单缺少 account-list-projection-pg-dirty-triggers 语句")
	}
	if _, err := tx.ExecContext(ctx, triggerStatement); err != nil {
		return nil, fmt.Errorf("刷新 account-list-projection dirty 触发器失败: %w", err)
	}
	detail["dirtyTriggersRefreshed"] = true

	if err := tx.Commit(); err != nil {
		return detail, err
	}
	fmt.Fprintf(os.Stderr, "revision 45 accounts.vendor_code 退役：一致性 CHECK 与 vendor_code 列已删除（FK 随列删），dirty 触发器组已按 rev45 文本重装\n")
	return detail, nil
}

// verifyAccountsVendorCodeDrop 复核三向终态：列不存在 + 一致性 CHECK 不存在
// + dirty 触发器函数源码不含 vendor_code。
func verifyAccountsVendorCodeDrop(ctx context.Context, dsn string) error {
	problems := []string{}
	present, err := columnExists(ctx, dsn, "juhe_business", "accounts", "vendor_code")
	if err != nil {
		return err
	}
	if present {
		problems = append(problems, "accounts.vendor_code 列仍在位")
	}
	checkCount, err := sqlScalar(ctx, dsn, `SELECT count(*) FROM pg_constraint AS c
		JOIN pg_class AS relation ON relation.oid = c.conrelid
		JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		WHERE namespace.nspname = 'juhe_business'
		  AND relation.relname = 'accounts'
		  AND c.conname = 'accounts_vendor_driver_consistency_check'`)
	if err != nil {
		return err
	}
	if checkCount > 0 {
		problems = append(problems, "CHECK accounts_vendor_driver_consistency_check 仍在位")
	}
	triggerUsesVendorCode, err := sqlScalar(ctx, dsn, `SELECT count(*) FROM pg_proc AS p
		JOIN pg_namespace AS namespace ON namespace.oid = p.pronamespace
		WHERE namespace.nspname = 'juhe_business'
		  AND p.proname = 'account_list_availability_accounts_update_dirty_statement_trigger'
		  AND position('vendor_code' in pg_get_functiondef(p.oid)) > 0`)
	if err != nil {
		return err
	}
	if triggerUsesVendorCode > 0 {
		problems = append(problems, "触发器函数 account_list_availability_accounts_update_dirty_statement_trigger 源码仍引用 vendor_code")
	}
	if len(problems) > 0 {
		return fmt.Errorf("revision 45 vendor_code 退役核验未通过：%s", strings.Join(problems, "；"))
	}
	return nil
}

// modelCheckCompositeSingleProfileStepID 是 revision 49 的步骤 ID（模型检测
// 综合计分与单档检测设计 §5.2）。
const modelCheckCompositeSingleProfileStepID = "model-check-composite-single-profile"

// modelCheckCompositeDropTargets 是 revision 49 的逐列 DROP 目标（Satisfied /
// Apply / Verify 与 DestructiveTargets 四处同源，避免披露与执行漂移）。
var modelCheckCompositeDropTargets = []schema.DestructiveTarget{
	{Schema: "juhe_business", Table: "model_quality_policies", Column: "profile"},
	{Schema: "juhe_business", Table: "model_quality_policies", Column: "timeout_penalty_enabled"},
	{Schema: "juhe_business", Table: "model_quality_schedules", Column: "profile"},
	{Schema: "juhe_business", Table: "model_quality_schedules", Column: "timeout_penalty_enabled"},
	{Schema: "juhe_business", Table: "account_quality_enforcements", Column: "profile"},
	{Schema: "juhe_j3b", Table: "account_quality_health_hourly", Column: "profile"},
	{Schema: "juhe_j3b", Table: "model_check_runs", Column: "trusted_comparison_enabled"},
	{Schema: "juhe_j3b", Table: "model_check_runs", Column: "trusted_comparison_available"},
}

// modelCheckCompositeSingleProfileSatisfied 判定 8 个目标列全部不存在（rev45
// 口径：fresh 空库表缺席按未满足处理，由 Apply 在受控建表后执行删列）。
func modelCheckCompositeSingleProfileSatisfied(ctx context.Context, dsn string) (bool, error) {
	for _, target := range modelCheckCompositeDropTargets {
		tablePresent, err := tableExists(ctx, dsn, target.Schema, target.Table)
		if err != nil {
			return false, err
		}
		if !tablePresent {
			return false, nil
		}
		present, err := columnExists(ctx, dsn, target.Schema, target.Table, target.Column)
		if err != nil {
			return false, err
		}
		if present {
			return false, nil
		}
	}
	return true, nil
}

// applyModelCheckCompositeSingleProfile 在单事务内完成 revision 49 的全部结构
// 收敛：8 个目标列逐列 DROP（内联列 CHECK 随列删）；中断即整体回滚，重跑幂等。
// 无数据迁移（历史 JSON 与 model_check_runs.profile 历史值原样保留）。
func applyModelCheckCompositeSingleProfile(ctx context.Context, dsn string) (upgradepipeline.Detail, error) {
	db, err := openPG(dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	detail := upgradepipeline.Detail{}
	for _, target := range modelCheckCompositeDropTargets {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(
			`ALTER TABLE %s.%s DROP COLUMN IF EXISTS %s`, target.Schema, target.Table, target.Column)); err != nil {
			return nil, fmt.Errorf("DROP COLUMN %s.%s.%s 失败: %w", target.Schema, target.Table, target.Column, err)
		}
	}
	detail["droppedColumns"] = len(modelCheckCompositeDropTargets)

	if err := tx.Commit(); err != nil {
		return detail, err
	}
	fmt.Fprintf(os.Stderr, "revision 49 模型检测单档与超时开关退役：8 个目标列已删除（内联列 CHECK 随列删；model_check_runs.profile 保留作历史判别列）\n")
	return detail, nil
}

// verifyModelCheckCompositeSingleProfile 用结构判据复核终态：8 个目标列不存在，
// 且每个目标列上的 CHECK 约束（contype='c'，列内联 CHECK 按列定位，不硬编码
// 约束名）也为零——CHECK 随 DROP COLUMN 自动删除，残留即删列不彻底。
func verifyModelCheckCompositeSingleProfile(ctx context.Context, dsn string) error {
	problems := []string{}
	for _, target := range modelCheckCompositeDropTargets {
		present, err := columnExists(ctx, dsn, target.Schema, target.Table, target.Column)
		if err != nil {
			return err
		}
		if present {
			problems = append(problems, fmt.Sprintf("%s.%s.%s 列仍在位", target.Schema, target.Table, target.Column))
		}
		checkCount, err := sqlScalar(ctx, dsn, `SELECT count(*) FROM pg_constraint AS c
			JOIN pg_class AS relation ON relation.oid = c.conrelid
			JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
			JOIN pg_attribute AS attr ON attr.attrelid = c.conrelid AND attr.attnum = ANY (c.conkey)
			WHERE c.contype = 'c'
			  AND namespace.nspname = $1
			  AND relation.relname = $2
			  AND attr.attname = $3`, target.Schema, target.Table, target.Column)
		if err != nil {
			return err
		}
		if checkCount > 0 {
			problems = append(problems, fmt.Sprintf("%s.%s.%s 列上仍有 %d 个 CHECK 约束", target.Schema, target.Table, target.Column, checkCount))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("revision 49 模型检测单档与超时开关退役核验未通过：%s", strings.Join(problems, "；"))
	}
	return nil
}

// upgradeSteps 返回 32 步骤注册表（revision 升序；引擎再做一次排序校验）。
// secret 为空时，凭据类 Check 不允许调用（第 8 步门禁保证到 Apply 阶段必有；
// dry-run 阶段 Check 若需要 secret 会以错误呈现——预检语义可接受）。
func upgradeSteps(primaryDSN, secret string) []upgradepipeline.Step {
	j3aDSN, j3bDSN, balanceDSN := upgradeTargets(primaryDSN)

	// accountConnectorManifest 读取 --manifest-in 指向的 JSON 确认清单（只读，
	// maintenance 容器以只读卷挂载；设计 §13.1 第 3 步）。缺失/不可解析直接
	// 返回错误：Preflight 与 Apply 都不进入迁移，账本与业务表零写入。
	accountConnectorManifest := func(env upgradepipeline.Env) (accountconnector.Manifest, error) {
		path := strings.TrimSpace(env.ManifestPath)
		if path == "" {
			return accountconnector.Manifest{}, errors.New("revision 37 account-connector-free-model-names 需要 --manifest-in <path>（停写窗口前由 dry-run 产出并人工确认）；无 manifest 不进入迁移")
		}
		payload, err := os.ReadFile(path)
		if err != nil {
			return accountconnector.Manifest{}, fmt.Errorf("读取 manifest %s: %w", path, err)
		}
		var manifest accountconnector.Manifest
		if err := json.Unmarshal(payload, &manifest); err != nil {
			return accountconnector.Manifest{}, fmt.Errorf("解析 manifest %s: %w", path, err)
		}
		return manifest, nil
	}

	studioCheck := func(ctx context.Context) (bool, error) {
		for _, table := range []string{"studio_assets", "studio_tasks", "studio_operations", "studio_user_asset_usage"} {
			exists, err := tableExists(ctx, primaryDSN, "juhe_business", table)
			if err != nil || exists {
				return false, err
			}
		}
		exists, err := columnExists(ctx, primaryDSN, "juhe_business", "api_keys", "studio_domains_json")
		if err != nil {
			return false, err
		}
		return !exists, nil
	}

	monitoringCheck := func(ctx context.Context) (bool, error) {
		for _, table := range []string{
			"system_metrics_samples", "system_metrics_hourly", "system_metrics_trend_windows",
			"process_event_loop_samples", "process_event_loop_hourly", "process_event_loop_trend_windows",
			"go_runtime_metrics_samples", "go_runtime_metrics_hourly", "go_runtime_metrics_trend_windows",
			"database_storage_snapshots", "table_storage_snapshots", "table_monitor_owner_leases",
		} {
			exists, err := tableExists(ctx, primaryDSN, "juhe_stats", table)
			if err != nil || exists {
				return false, err
			}
		}
		return true, nil
	}

	// capabilityRecordSealed 是能力域步骤达成判据的**记录臂**：gateway 启动
	// 门禁要求阶段记录 m2_finalized 存在（verify CLI 的 postflight 只校验域值
	// 不校验记录——P2 演练实锤的假阳性根源），故记录检查必须独立成臂且与
	// gateway 门禁同源。封存判定只认 stage：ruleVersion 1/2 都是「已封存」
	// 事实（revision 29 只升级 ruleVersion，不改封存语义），版本分流见
	// capabilityCheck 与 capabilityV2RecordUpgraded。
	capabilityRecordSealed := func(ctx context.Context) (bool, error) {
		value, err := sqlScalar(ctx, primaryDSN,
			`SELECT count(*) FROM juhe_business.global_settings
			 WHERE key = 'account_capability_domain_migration'
			   AND value_json::jsonb->>'stage' = 'm2_finalized'`)
		if err != nil {
			return false, err
		}
		return value > 0, nil
	}
	// capabilityRecordRuleVersionIs1 报告记录是否仍是存量 ruleVersion=1
	//（revision 29 待升级态）。
	capabilityRecordRuleVersionIs1 := func(ctx context.Context) (bool, error) {
		value, err := sqlScalar(ctx, primaryDSN,
			`SELECT count(*) FROM juhe_business.global_settings
			 WHERE key = 'account_capability_domain_migration'
			   AND value_json::jsonb->>'stage' = 'm2_finalized'
			   AND value_json::jsonb->>'ruleVersion' = '1'`)
		if err != nil {
			return false, err
		}
		return value > 0, nil
	}
	capabilityCheck := func(ctx context.Context) (bool, error) {
		sealed, err := capabilityRecordSealed(ctx)
		if err != nil || !sealed {
			return sealed, err
		}
		// 记录仍是 ruleVersion=1（revision 29 待升级态）时，新二进制的严格
		// 读取（期望 2）必然拒绝，postflight 假失败；数据面迁移早已封存，
		// revision 4 视为达成，版本升级与重推导归 revision 29 步骤。
		pendingUpgrade, err := capabilityRecordRuleVersionIs1(ctx)
		if err != nil {
			return false, err
		}
		if pendingUpgrade {
			return true, nil
		}
		code, _ := callResult(func() int {
			return accountCapabilityDomainVerifyResult(primaryDSN, secret, "m2-cutover", "postflight")
		})
		return code == 0, nil
	}
	// capabilityV2Check 是 revision 29 步骤的达成判据：记录已升级 ruleVersion=2
	// 且数据面对账收敛（失败/混合清单清零、直接涉及行现域 == v2 推导域）。
	capabilityV2Check := func(ctx context.Context) (bool, error) {
		upgraded, err := sqlScalar(ctx, primaryDSN,
			`SELECT count(*) FROM juhe_business.global_settings
			 WHERE key = 'account_capability_domain_migration'
			   AND value_json::jsonb->>'stage' = 'm2_finalized'
			   AND value_json::jsonb->>'ruleVersion' = '2'`)
		if err != nil {
			return false, err
		}
		if upgraded == 0 {
			return false, nil
		}
		db, err := openPG(primaryDSN)
		if err != nil {
			return false, err
		}
		defer db.Close()
		report, verifyErr := capabilitydomain.VerifyRuleVersionV2(ctx, db, capabilitydomain.V2UpgradeOptions{Secret: secret})
		if verifyErr != nil {
			return false, verifyErr
		}
		return report.Ready(), nil
	}
	// capabilityRetirementCheck 是 revision 30 步骤的达成判据：全部五域账户
	// （含软删除行）凭据无 supported_endpoint_modes 键且
	// account_endpoint_modes 无五域账户连接行（fresh 库表不存在/为空视为满
	// 足）。
	capabilityRetirementCheck := func(ctx context.Context) (bool, error) {
		db, err := openPG(primaryDSN)
		if err != nil {
			return false, err
		}
		defer db.Close()
		report, verifyErr := capabilitydomain.VerifyCapabilityDeclarationRetirement(ctx, db, capabilitydomain.DeclarationRetirementOptions{Secret: secret})
		if verifyErr != nil {
			return false, verifyErr
		}
		return report.Ready(), nil
	}

	schedprefCheck := func(ctx context.Context) (bool, error) {
		code, _ := callResult(func() int {
			return schedulingPreferencesVerifyResult(primaryDSN, "postflight")
		})
		return code == 0, nil
	}

	upstreamCheck := func(ctx context.Context) (bool, error) {
		code, _ := callResult(func() int {
			return upstreamBaseURLVerifyResult(primaryDSN, "postflight", secret)
		})
		return code == 0, nil
	}

	return []upgradepipeline.Step{
		{
			Revision: 30, ID: "capability-domain-declaration-retirement",
			Title:                 "五域上游接口能力声明退役（凭据键 + 连接行清洗）",
			Target:                upgradepipeline.TargetPrimary,
			RequiredBeforeStartup: true,
			ImplVersion:           1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return capabilityRetirementCheck(ctx)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return nil, err
				}
				defer db.Close()
				result, err := capabilitydomain.RetireCapabilityDeclarations(ctx, db, capabilitydomain.DeclarationRetirementOptions{Secret: secret})
				detail := upgradepipeline.Detail{
					"scannedAccounts":       result.ScannedAccounts,
					"credentialKeysRemoved": result.CredentialKeysRemoved,
					"connectionRowsDeleted": result.ConnectionRowsDeleted,
					"failures":              len(result.Failures),
				}
				if err != nil {
					return detail, err
				}
				if !result.Ready() {
					fmt.Fprintf(os.Stderr, "revision 30 五域声明退役未收敛：失败清单 %d 项\n", len(result.Failures))
					return detail, nil
				}
				fmt.Fprintf(os.Stderr, "revision 30 五域声明退役：扫描 %d 个五域账户、清除凭据键 %d 行、删除连接行 %d 条\n",
					result.ScannedAccounts, result.CredentialKeysRemoved, result.ConnectionRowsDeleted)
				return detail, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				db, err := openPG(primaryDSN)
				if err != nil {
					return err
				}
				defer db.Close()
				report, err := capabilitydomain.VerifyCapabilityDeclarationRetirement(ctx, db, capabilitydomain.DeclarationRetirementOptions{Secret: secret})
				if err != nil {
					return err
				}
				if !report.Ready() {
					return fmt.Errorf("revision 30 五域声明退役核验未通过：失败清单 %d 项、残留凭据键 %d 行、残留连接行 %d 条",
						len(report.Failures), report.PendingCredentialKeys, report.PendingConnectionRows)
				}
				return nil
			},
		},
		{
			// 2026-11-22 授权治理模型大简化裁决：revision 28/29/30 未上生产仅
			// dev、无兼容包袱，审批/冷却/快照/复核机制根治退役。Destructive=true：
			// expand 相被引擎过滤，contract/all 相在单事务内 DROP 四张退役表与
			// 29 条退役列（含补删批的 runtime/grants limits_json 建表基列）、
			// 重建三个 7 值 status CHECK、收敛存量状态并 DELETE 授权来源 quota
			// scope binding 行。Satisfied/Verify 同源（四表缺席 + grants CHECK
			// 无旧审批词表 + 退役列缺席 + 授权绑定行清零）；fresh 库 ensure 即
			// 目标形状，Satisfied 即刻为真。DROP 不可回滚，执行前必须完成可
			// 恢复备份。
			Revision: 31, ID: "authz-claim-simplification",
			Title:                 "授权治理简化：审批/冷却/快照/复核机制退役（表与列 DROP + 状态收敛）",
			Target:                upgradepipeline.TargetPrimary,
			Destructive:           true,
			RequiredBeforeStartup: true,
			ImplVersion:           1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return authzClaimSimplificationSatisfied(ctx, primaryDSN)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				return applyAuthzClaimSimplification(ctx, primaryDSN)
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				return verifyAuthzClaimSimplification(ctx, primaryDSN)
			},
		},
		{
			// 2026-11-22 用户裁决：授权团队不记录历史成员——成员移除即硬删除，
			// 「已移除」历史读取面（members/history 路由族）与软删除支撑列一并
			// 退役。Destructive=true：contract/all 相在单事务内 DELETE 存量
			// status='removed' 历史行、DROP status/removed_at 两列、重建成员表
			// 索引（partial 唯一索引改全列唯一）。Satisfied/Verify 同源（两列
			// 缺席 + 新唯一索引在位）；fresh 库 ensure 即目标形状，删除不可
			// 回滚，执行前必须完成可恢复备份。
			Revision: 32, ID: "team-member-history-retirement",
			Title:                 "授权团队历史成员退役（移除即硬删除 + 支撑列/索引收敛）",
			Target:                upgradepipeline.TargetPrimary,
			Destructive:           true,
			RequiredBeforeStartup: true,
			ImplVersion:           1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return teamMemberHistoryRetirementSatisfied(ctx, primaryDSN)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				return applyTeamMemberHistoryRetirement(ctx, primaryDSN)
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				satisfied, err := teamMemberHistoryRetirementSatisfied(ctx, primaryDSN)
				if err != nil {
					return err
				}
				if !satisfied {
					return fmt.Errorf("revision 32 历史成员退役核验未通过：成员表支撑列或唯一索引未收敛")
				}
				return nil
			},
		},
		{
			// 2026-11-23 用户裁决：归还动作退役——接收方终止使用只有「停用」
			// 一条路径（可逆），授权方终止对方使用走「回收」（不可逆）。
			// Destructive=true：contract/all 相在单事务内把三表存量
			// status='returned' 归并为 'paused'（grants/sources 清
			// ended_at/ended_reason，runtime 只翻状态；sources 另清
			// 归还时间/归还人）、DROP sources returned_at/returned_by
			// 两列、ADD runtime grantee_paused_at 停用标记列（§9.2）、重建 3 个
			// 6 值 status CHECK 与 grants/sources 两条终态三分支 ended_at CHECK。
			// Satisfied/Verify 同源（三表 CHECK 不含 returned 词表 +
			// returned_at 列缺席 + grantee_paused_at 列在位 + 库内无 returned
			// 行）；fresh 库 ensure 即目标形状，Satisfied 即刻为真。DROP 不可
			// 回滚，执行前必须完成可恢复备份。
			Revision: 33, ID: "authz-return-retirement",
			Title:                 "授权归还退役：存量 returned 归并 paused + 归还列/词表 CHECK 收敛",
			Target:                upgradepipeline.TargetPrimary,
			Destructive:           true,
			RequiredBeforeStartup: true,
			ImplVersion:           1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return authzReturnRetirementSatisfied(ctx, primaryDSN)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				return applyAuthzReturnRetirement(ctx, primaryDSN)
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				return verifyAuthzReturnRetirement(ctx, primaryDSN)
			},
		},
		{
			Revision: 29, ID: "capability-domain-vector-rerank",
			Title:                 "AI 账户能力域向量/重排拆分（阶段记录 ruleVersion 2 升级 + 推导 v2 重推导）",
			Target:                upgradepipeline.TargetPrimary,
			RequiredBeforeStartup: true,
			ImplVersion:           1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return capabilityV2Check(ctx)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return nil, err
				}
				defer db.Close()
				result, err := capabilitydomain.UpgradeRuleVersionV2(ctx, db, capabilitydomain.V2UpgradeOptions{Secret: secret})
				detail := upgradepipeline.Detail{
					"recordUpgraded":    result.RecordUpgraded,
					"accountsTotal":     result.AccountsTotal,
					"reassignedRows":    result.ReassignedRows,
					"mixedDeclarations": len(result.MixedDeclarations),
					"failures":          len(result.Failures),
				}
				if len(result.Reassigned) > 0 {
					detail["reassigned"] = result.Reassigned
				}
				if len(result.MixedDeclarations) > 0 {
					fmt.Fprintf(os.Stderr, "revision 29 能力域向量/重排拆分被阻断：%d 个混合声明账户需人工拆分（明细见 mixedDeclarations，建议按向量/重排域各拆独立账户）\n", len(result.MixedDeclarations))
					return detail, nil
				}
				if err != nil {
					return detail, err
				}
				if !result.Ready() {
					fmt.Fprintf(os.Stderr, "revision 29 能力域向量/重排拆分未收敛：失败清单 %d 项\n", len(result.Failures))
					return detail, nil
				}
				fmt.Fprintf(os.Stderr, "revision 29 能力域向量/重排拆分：记录升级 %v、扫描 %d 账户、重写 %d 行\n",
					result.RecordUpgraded, result.AccountsTotal, result.ReassignedRows)
				return detail, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				db, err := openPG(primaryDSN)
				if err != nil {
					return err
				}
				defer db.Close()
				report, err := capabilitydomain.VerifyRuleVersionV2(ctx, db, capabilitydomain.V2UpgradeOptions{Secret: secret})
				if err != nil {
					return err
				}
				if !report.Ready() {
					return fmt.Errorf("revision 29 对账未收敛：失败清单 %d 项、混合声明 %d 项、pending %d 行",
						len(report.Failures), len(report.MixedDeclarations), report.PendingRows)
				}
				return nil
			},
		},
		{
			Revision: 28, ID: "authz-recipient-consent-governance",
			Title:                 "授权接收方确认与来源治理（legacy 回填、快照、约束/外键收紧）",
			Target:                upgradepipeline.TargetPrimary,
			Destructive:           true,
			RequiredBeforeStartup: true,
			ImplVersion:           1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return false, err
				}
				defer db.Close()
				return authzgovernance.Satisfied(ctx, db, secret)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return nil, err
				}
				defer db.Close()
				result, err := authzgovernance.Apply(ctx, db, authzgovernance.Options{Secret: secret})
				detail := upgradepipeline.Detail{
					"sourcesMapped":             result.SourcesMapped,
					"sourcesStatusMigrated":     result.SourcesStatusMigrated,
					"sourcesRevisionBackfilled": result.SourcesRevisionBackfilled,
					"grantsLegacyMarked":        result.GrantsLegacyMarked,
					"groupSnapshotsCreated":     result.GroupSnapshotsCreated,
					"groupSettingsBackfilled":   result.GroupSettingsBackfilled,
					"pendingTtlBackfilled":      result.PendingTTLBackfilled,
					"legacyNotifications":       result.LegacyNotifications,
					"constraintsValidated":      result.ConstraintsValidated,
					"foreignKeysTightened":      result.ForeignKeysTightened,
					"orphanSources":             result.OrphanSources,
					"orphanGrants":              result.OrphanGrants,
					"blockedReasons":            result.BlockedReasons,
				}
				if errors.Is(err, authzgovernance.ErrNeedsReview) {
					fmt.Fprintf(os.Stderr, "revision 28 授权迁移被阻断：%s\n", strings.Join(result.BlockedReasons, "; "))
					return detail, nil
				}
				if err != nil {
					return detail, err
				}
				fmt.Fprintf(os.Stderr, "revision 28 授权迁移：source grant_id %d、状态迁移 %d、legacy 修订回填 %d、grant legacy %d、快照 %d、settings %d、pending TTL %d、复核通知 %d\n",
					result.SourcesMapped, result.SourcesStatusMigrated, result.SourcesRevisionBackfilled,
					result.GrantsLegacyMarked, result.GroupSnapshotsCreated, result.GroupSettingsBackfilled,
					result.PendingTTLBackfilled, result.LegacyNotifications)
				return detail, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				db, err := openPG(primaryDSN)
				if err != nil {
					return err
				}
				defer db.Close()
				return authzgovernance.Verify(ctx, db, secret)
			},
		},
		{
			Revision: 1, ID: "j3a-proxy-latency-pg",
			Title: "J3a 代理延迟检测 PostgreSQL 表与索引预置", Target: upgradepipeline.TargetJ3A,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				code, _ := callResult(func() int { return j3aProxyLatencyBootstrapResult(ctx, j3aDSN, false) })
				return code == 0, nil
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				if err := upgradepipeline.EnsureTargetSchema(ctx, j3aDSN, upgradepipeline.TargetJ3A); err != nil {
					return nil, err
				}
				code, output := callResult(func() int { return j3aProxyLatencyBootstrapResult(ctx, j3aDSN, true) })
				if code != 0 {
					return upgradepipeline.Detail{"output": output}, exitErr("j3a 预置", output, code)
				}
				return upgradepipeline.Detail{"output": output}, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				code, _ := callResult(func() int { return j3aProxyLatencyBootstrapResult(ctx, j3aDSN, false) })
				if code != 0 {
					return fmt.Errorf("J3a 表/索引契约未就绪（退出码 %d）", code)
				}
				return nil
			},
		},
		{
			Revision: 2, ID: "j3b-model-check-pg",
			Title: "J3b 模型检测 PostgreSQL 表预置与 trigger_kind 词表", Target: upgradepipeline.TargetJ3B,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				code, _ := callResult(func() int { return j3bModelCheckBootstrapResult(ctx, j3bDSN, false) })
				return code == 0, nil
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				if err := upgradepipeline.EnsureTargetSchema(ctx, j3bDSN, upgradepipeline.TargetJ3B); err != nil {
					return nil, err
				}
				code, output := callResult(func() int { return j3bModelCheckBootstrapResult(ctx, j3bDSN, true) })
				if code != 0 {
					return upgradepipeline.Detail{"output": output}, exitErr("j3b 预置", output, code)
				}
				return upgradepipeline.Detail{"output": output}, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				code, _ := callResult(func() int { return j3bModelCheckBootstrapResult(ctx, j3bDSN, false) })
				if code != 0 {
					return fmt.Errorf("J3b 表/CHECK 契约未就绪（退出码 %d）", code)
				}
				return nil
			},
		},
		{
			Revision: 3, ID: "account-balance-pg",
			Title: "J2 账户余额 PostgreSQL 四表预置", Target: upgradepipeline.TargetAccountBalance,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				for _, table := range []string{
					"account_balance_owner_leases", "account_balance_account_leases",
					"account_balance_snapshots", "account_balance_outcomes",
				} {
					exists, err := tableExists(ctx, balanceDSN, "juhe_jobs", table)
					if err != nil || !exists {
						return false, err
					}
				}
				return true, nil
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				if err := upgradepipeline.EnsureTargetSchema(ctx, balanceDSN, upgradepipeline.TargetAccountBalance); err != nil {
					return nil, err
				}
				code, output := callResult(func() int { return accountBalanceBootstrapResult(ctx, balanceDSN) })
				if code != 0 {
					return upgradepipeline.Detail{"output": output}, exitErr("账户余额预置", output, code)
				}
				return upgradepipeline.Detail{"output": output}, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				for _, table := range []string{
					"account_balance_owner_leases", "account_balance_account_leases",
					"account_balance_snapshots", "account_balance_outcomes",
				} {
					exists, err := tableExists(ctx, balanceDSN, "juhe_jobs", table)
					if err != nil {
						return err
					}
					if !exists {
						return fmt.Errorf("juhe_jobs.%s 缺失", table)
					}
				}
				return nil
			},
		},
		{
			Revision: 4, ID: "capability-domain",
			Title: "AI 账户能力域赋域迁移（m1→m2-cutover）", Target: upgradepipeline.TargetPrimary,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return capabilityCheck(ctx)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				// 两阶段状态机固定 m1→m2-cutover 顺序（中间态持久于阶段记录，
				// 重复执行对已完成阶段为 no-op——设计 §10 注）。
				code, output := callResult(func() int {
					return accountCapabilityDomainMigrateResult(primaryDSN, secret, "m1", true, true, true)
				})
				if code != 0 {
					return upgradepipeline.Detail{"stage": "m1", "output": output}, exitErr("能力域 m1", output, code)
				}
				code, output = callResult(func() int {
					return accountCapabilityDomainMigrateResult(primaryDSN, secret, "m2-cutover", true, true, true)
				})
				if code != 0 {
					return upgradepipeline.Detail{"stage": "m2-cutover", "output": output}, exitErr("能力域 m2-cutover", output, code)
				}
				// 全新空库（零账户）补走 ensure 同源的自动封存：upgrade 绕过
				// runStorageBootstrap，SealFreshInstall 必须在此显式补位，否则
				// gateway 能力域门禁会拦死全新安装（P2 演练实锤）。
				sealed, sealErr := capabilityRecordSealed(ctx)
				if sealErr != nil {
					return upgradepipeline.Detail{"stage": "m2-cutover"}, sealErr
				}
				if !sealed {
					db, openErr := openPG(primaryDSN)
					if openErr != nil {
						return upgradepipeline.Detail{"stage": "m2-cutover"}, openErr
					}
					if _, sealErr := capabilitydomain.SealFreshInstall(ctx, db); sealErr != nil {
						db.Close()
						return upgradepipeline.Detail{"stage": "m2-cutover"}, sealErr
					}
					db.Close()
				}
				return upgradepipeline.Detail{"stage": "m2-cutover", "output": output}, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				satisfied, err := capabilityCheck(ctx)
				if err != nil {
					return err
				}
				if !satisfied {
					return errors.New("能力域阶段记录未达 m2_finalized")
				}
				return nil
			},
		},
		{
			Revision: 5, ID: "scheduling-preferences",
			Title: "调度偏好独立实体绑定回填", Target: upgradepipeline.TargetPrimary,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return schedprefCheck(ctx)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				code, output := callResult(func() int {
					return schedulingPreferencesMigrateResult(primaryDSN, true, true, true)
				})
				if code != 0 {
					return upgradepipeline.Detail{"output": output}, exitErr("调度偏好迁移", output, code)
				}
				return upgradepipeline.Detail{"output": output}, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				satisfied, err := schedprefCheck(ctx)
				if err != nil {
					return err
				}
				if !satisfied {
					return errors.New("调度偏好迁移完成记录未达 completed 或存在残留")
				}
				return nil
			},
		},
		{
			Revision: 6, ID: "merge-super-groups",
			Title: "merge 路由策略迁移至超级分组", Target: upgradepipeline.TargetPrimary,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				value, err := sqlScalar(ctx, primaryDSN,
					`SELECT count(*) FROM juhe_business.route_strategies WHERE mode = 'merge'`)
				if err != nil {
					return false, err
				}
				return value == 0, nil
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				code, output := callResult(func() int {
					return mergeSuperGroupsMigrationResult(false, primaryDSN, upgradeManifestTempPath("merge-super-groups"), "upgrade-merge-super-groups", true, true, true)
				})
				if code != 0 {
					return upgradepipeline.Detail{"output": output}, exitErr("超级分组迁移", output, code)
				}
				return upgradepipeline.Detail{"output": output}, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				value, err := sqlScalar(ctx, primaryDSN,
					`SELECT count(*) FROM juhe_business.route_strategies WHERE mode = 'merge'`)
				if err != nil {
					return err
				}
				if value != 0 {
					return fmt.Errorf("仍存在 %d 条 mode='merge' 策略", value)
				}
				return nil
			},
		},
		{
			Revision: 8, ID: "upstream-base-url-version-root",
			Title: "上游 Base URL 版本根语义回填", Target: upgradepipeline.TargetPrimary,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return upstreamCheck(ctx)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				// CLI 自 2026-12-06 起强制 --manifest-out（apply 后归档供复核），
				// runner 直连调用必须提供落盘路径（空串会以退出码 2 拒绝）。
				code, output := callResult(func() int {
					return upstreamBaseURLMigrationResult(false, primaryDSN, upgradeManifestTempPath("upstream-base-url-version-root"), secret, true, true, true)
				})
				if code != 0 {
					return upgradepipeline.Detail{"output": output}, exitErr("Base URL 回填", output, code)
				}
				return upgradepipeline.Detail{"output": output}, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				satisfied, err := upstreamCheck(ctx)
				if err != nil {
					return err
				}
				if !satisfied {
					return errors.New("上游 Base URL postflight 核验未通过")
				}
				return nil
			},
		},
		{
			Revision: 9, ID: "success-cost-backfill",
			Title: "六表 success_cost_usd 历史回填", Target: upgradepipeline.TargetPrimary,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				exists, err := tableExists(ctx, primaryDSN, "juhe_stats", "backfill_progress")
				if err != nil || !exists {
					return false, err
				}
				total, err := sqlScalar(ctx, primaryDSN, `SELECT count(*) FROM juhe_stats.backfill_progress`)
				if err != nil {
					return false, err
				}
				done, err := sqlScalar(ctx, primaryDSN, `SELECT count(*) FROM juhe_stats.backfill_progress WHERE status = 'done'`)
				if err != nil {
					return false, err
				}
				return total >= 6 && done == total, nil
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				code, output := callResult(func() int { return applySuccessCostBackfillResult(primaryDSN, false) })
				if code != 0 {
					return upgradepipeline.Detail{"output": output}, exitErr("成功成本回填", output, code)
				}
				return upgradepipeline.Detail{"output": output}, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				satisfied, err := sqlScalar(ctx, primaryDSN,
					`SELECT count(*) FROM juhe_stats.backfill_progress WHERE status <> 'done'`)
				if err != nil {
					return err
				}
				if satisfied != 0 {
					return fmt.Errorf("backfill_progress 存在 %d 条非 done 行", satisfied)
				}
				return nil
			},
		},
		{
			Revision: 10, ID: "studio-retirement",
			Title: "媒体工作室遗留清退", Target: upgradepipeline.TargetPrimary,
			Destructive: true,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return studioCheck(ctx)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				code, output := callResult(func() int {
					return studioRetirementResult(primaryDSN, true, true, true)
				})
				if code != 0 {
					return upgradepipeline.Detail{"output": output}, exitErr("studio 清退", output, code)
				}
				return upgradepipeline.Detail{"output": output}, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				satisfied, err := studioCheck(ctx)
				if err != nil {
					return err
				}
				if !satisfied {
					return errors.New("studio 遗留对象未清退干净")
				}
				return nil
			},
		},
		{
			Revision: 11, ID: "drop-retired-monitoring-tables",
			Title: "12 张退役监控表清退", Target: upgradepipeline.TargetPrimary,
			Destructive: true,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return monitoringCheck(ctx)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				code, output := callResult(func() int {
					return dropRetiredMonitoringTablesResult(primaryDSN, true, true, true)
				})
				if code != 0 {
					return upgradepipeline.Detail{"output": output}, exitErr("监控表清退", output, code)
				}
				return upgradepipeline.Detail{"output": output}, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				satisfied, err := monitoringCheck(ctx)
				if err != nil {
					return err
				}
				if !satisfied {
					return errors.New("退役监控表未清退干净")
				}
				return nil
			},
		},
		{
			Revision: 12, ID: "account-default-resources",
			Title: "系统账户默认资源家族回填", Target: upgradepipeline.TargetPrimary,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				// P1 简化判据：无系统账户即满足（fresh adopt）；存量库一律执行
				// 幂等命令（完成态零写入，§10 命令语义）。弱判据在步骤注释声明。
				value, err := sqlScalar(ctx, primaryDSN, `SELECT count(*) FROM juhe_business.system_accounts`)
				if err != nil {
					return false, err
				}
				return value == 0, nil
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				code, output := callResult(func() int {
					return accountDefaultResourcesResult(primaryDSN, secret, true)
				})
				if code != 0 {
					return upgradepipeline.Detail{"output": output}, exitErr("默认资源回填", output, code)
				}
				return upgradepipeline.Detail{"output": output}, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				// P1 简化：Apply 退出码 0 即通过（命令内部含逐账户报告与
				// 幂等保证）；独立完成态谓词随 P2 补强。
				return nil
			},
		},
		{
			Revision: 13, ID: "account-schedulable-normalization",
			Title: "active 账户 schedulable 存量归一（状态派生收敛）", Target: upgradepipeline.TargetPrimary,
			ImplVersion: 1,
			// T91-3：schedulable 改为状态派生后，历史「active + 不可调度」行
			// 收敛为可调度。Satisfied 与 Verify 同源（同一完成态谓词）。
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				value, err := sqlScalar(ctx, primaryDSN, schedulableNormalizationPendingSQL)
				if err != nil {
					return false, err
				}
				return value == 0, nil
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				affected, err := sqlExecCount(ctx, primaryDSN, schedulableNormalizationUpdateSQL)
				if err != nil {
					return nil, err
				}
				// 受影响行数同时进 detail_json（账本记录）与 stderr（运维可见；
				// stdout 留给单行 JSON 报告）。
				fmt.Fprintf(os.Stderr, "active 账户 schedulable 归一：%d 行\n", affected)
				return upgradepipeline.Detail{"updatedRows": affected}, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				pending, err := sqlScalar(ctx, primaryDSN, schedulableNormalizationPendingSQL)
				if err != nil {
					return err
				}
				if pending > 0 {
					return fmt.Errorf("仍有 %d 个 active 账户 schedulable=0 未归一", pending)
				}
				return nil
			},
		},
		{
			// PLAN-20261106T162344524Z 批次C（2026-11-07 裁决：不支持跨协议模型
			// 映射）。Destructive=true：expand 相被引擎过滤（只推进
			// schema_revision=20、旧二进制保持可读），contract/all 相执行归一→
			// 删除→删 schema 并把 min_readable 推到 20。Satisfied/Verify 与
			// Apply 同源（entryMigrationRetirementSatisfied /
			// verifyEntryMigrationRetirement 共用谓词）；dry-run 由 Satisfied
			// 求值时把逐阶段计数打到 stderr 供停写窗口前核对。批次 D 撤除了
			// ensure-schema 的 juhe_codex_context 预建 DDL：fresh 库 schema 恒
			// 不存在，Satisfied 即刻为真（无行可删、无 schema 可清退）；存量库
			// 升级时由本步骤实际执行 Apply 并清退，终态无 schema。
			// 账本契约一个 revision 只能注册一个步骤（schema_migrations.revision
			// 主键 + validateRegistry 唯一校验），三个阶段合入本条目，逐阶段 ID
			// 与计数进 detail_json。
			Revision: 20, ID: "retire-cross-protocol-entry-mappings",
			Title:       "退役跨协议入口映射：legacy family 归一、非合规行删除与 juhe_codex_context schema 清退",
			Target:      upgradepipeline.TargetPrimary,
			Destructive: true,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				satisfied, counters, err := entryMigrationRetirementSatisfied(ctx, primaryDSN)
				if err != nil {
					return false, err
				}
				if !satisfied && counters != nil {
					counters.logPending(os.Stderr)
				}
				return satisfied, nil
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				return applyEntryMigrationRetirement(ctx, primaryDSN)
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				return verifyEntryMigrationRetirement(ctx, primaryDSN)
			},
		},
		{
			// 普通分组可选调度策略设计 §5（2026-11-09 裁决）。Destructive=true：
			// expand 相被引擎过滤，contract/all 相执行分组策略迁移。Satisfied/
			// Verify 同源（groupPolicySatisfied / 内核完成态谓词）；Apply 与
			// migrate-group-policy CLI 共用迁移内核，needs_review 行阻断并停账
			// 本于 running（升级前先跑 CLI --dry-run 复核 manifest）。
			Revision: 22, ID: "retire-high-concurrency-groups",
			Title:       "high_concurrency 分组迁移为 personal + 两键调度策略（groups 与 group_authorization_settings）",
			Target:      upgradepipeline.TargetPrimary,
			Destructive: true,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return groupPolicySatisfied(ctx, primaryDSN)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				return applyGroupPolicyMigration(ctx, primaryDSN)
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				return verifyGroupPolicyMigration(ctx, primaryDSN)
			},
		},
		{
			// 2026-11-10 用户裁决：shard 目录四表没有现行需求，生产写入只写
			// usage_records。Destructive=true：停写窗口内按 FK 依赖顺序 DROP；
			// Satisfied/Verify 同源（四表全部缺席）。DROP 不可回滚，执行前必须
			// 完成可恢复备份。
			Revision: 23, ID: "retire-usage-shard-catalog",
			Title:       "退役 usage shard 目录四表（juhe_usage.usage_record_shard_*）",
			Target:      upgradepipeline.TargetPrimary,
			Destructive: true,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return usageShardCatalogSatisfied(ctx, primaryDSN)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				return applyUsageShardCatalogRetirement(ctx, primaryDSN)
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				satisfied, err := usageShardCatalogSatisfied(ctx, primaryDSN)
				if err != nil {
					return err
				}
				if !satisfied {
					return errors.New("usage shard 目录四表未清退干净")
				}
				return nil
			},
		},
		{
			// API Key 单 IP 并发限制设计 §4（2026-11-19 裁决）。Destructive=true：
			// expand 相被引擎过滤，contract/all 相执行数据迁移；DDL 加法列由
			// 加法相幂等补齐。Satisfied/Verify 同源（内核完成态谓词）；Apply 与
			// migrate-key-client-ip-limit CLI 共用迁移内核；needs_review 零写入
			// 后由 Verify 失败以 exit 3 停账本（升级前先跑 CLI --dry-run 复核）。
			Revision: 25, ID: "migrate-key-client-ip-limit",
			Title:       "单 IP 并发限制从分组迁移至 API Key（分组策略单键化）",
			Target:      upgradepipeline.TargetPrimary,
			Destructive: true,
			// 新 gateway/jobs 直接读 api_keys.client_ip_concurrency_limit，并在
			// 运行时不读旧分组键；跳过本数据迁移会让新二进制把所有 Key 当默认
			// -1（不限制）运行，属「启动前必需」，expand 必须 blocked（T213）。
			RequiredBeforeStartup: true,
			ImplVersion:           1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return keyClientIPLimitSatisfied(ctx, primaryDSN)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				return applyKeyClientIPLimitMigration(ctx, primaryDSN)
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				return verifyKeyClientIPLimitMigration(ctx, primaryDSN)
			},
		},
		{
			// PLAN-20261125T134956381Z P1（2026-11-26 用户裁决，自定义模型与模型
			// 映射设计 §13）。Destructive=true：停写窗口单事务九步（计划
			// §5.3 八步交换 + T248 存量形状收敛）——支持项改 identity+match_mode、
			// 映射目标 ID 化、检查模型改复合外键、models personal/system_account_id
			// 退役、vendors 默认列退役；第 9 步补建运行时交接表、退役旧运行时唯一
			// 索引、六个授权域外键重建为 RESTRICT。RequiredBeforeStartup=true：新
			// gateway/jobs 运行时直接读新形状，expand 跳过会在旧数据上运行，必须
			// blocked。
			//
			// Preflight 在 MarkRunning 之前只读复算差异并比对 --manifest-in 的
			// diffHash（计划 §5.3 manifest 入口与复核、第三轮终审裁决）：哈希
			// 不一致或决策不完整时账本零写入，报告保持 binary-only，旧二进制可
			// 直接启动。Apply 事务内以同一 buildPlan 全量复验后再执行八步交换与第 9 步收敛；
			// Satisfied/Verify 同源（accountconnector.verifyShapeAndData：fresh
			// 新形状库天然通过 → adopt，旧形状库 Apply 后由同一谓词复核）。
			Revision: 37, ID: "account-connector-free-model-names",
			Title:                 "账户连接器与自由模型名迁移：支持项 identity+匹配模式、映射目标 ID 化、检查模型复合外键、个人目录/供应商默认列退役与存量形状收敛",
			Target:                upgradepipeline.TargetPrimary,
			Destructive:           true,
			RequiredBeforeStartup: true,
			ImplVersion:           1,
			Preflight: func(ctx context.Context, env upgradepipeline.Env) error {
				manifest, err := accountConnectorManifest(env)
				if err != nil {
					return err
				}
				db, err := openPG(primaryDSN)
				if err != nil {
					return err
				}
				defer db.Close()
				_, err = accountconnector.Preflight(ctx, db, manifest)
				return err
			},
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return false, err
				}
				defer db.Close()
				return accountconnector.Satisfied(ctx, db)
			},
			Apply: func(ctx context.Context, env upgradepipeline.Env) (upgradepipeline.Detail, error) {
				manifest, err := accountConnectorManifest(env)
				if err != nil {
					return nil, err
				}
				db, err := openPG(primaryDSN)
				if err != nil {
					return nil, err
				}
				defer db.Close()
				report, applyErr := accountconnector.Apply(ctx, db, manifest)
				blocking := 0
				for _, item := range report.Items {
					if item.Blocking {
						blocking++
					}
				}
				detail := upgradepipeline.Detail{
					"diffHash":      report.DiffHash,
					"blockingCount": blocking,
					"counts":        report.Counts,
				}
				if applyErr != nil {
					return detail, applyErr
				}
				return detail, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				db, err := openPG(primaryDSN)
				if err != nil {
					return err
				}
				defer db.Close()
				return accountconnector.Verify(ctx, db)
			},
		},
		{
			// 供应商与上游协议面重构设计 §9.11/§9.4（2026-11-28 收口批，T253）。
			// Destructive=true：单事务五步——accounts.type 重命名 account_type（含 NOT NULL 约束随列更名）、
			// DROP protocol_code/protocol_version 两列、DROP protocols/
			// protocol_endpoint_families 两旧表、fresh DDL 同文刷新可用性 dirty
			// 触发器函数。RequiredBeforeStartup=true：新二进制读 account_type 并由
			// registry surface 派生协议身份，expand blocked，必须 --phase=all 停写
			// 窗口执行。Satisfied/Verify 同源（type 缺席 + account_type 在位 +
			// protocol 两列缺席 + 两旧表缺席）；fresh 库 ensure 即目标形状。
			// DROP 不可回滚，执行前必须完成可恢复备份。
			Revision: 38, ID: "account-schema-final-convergence",
			Title:                 "目标 schema 最后一批收敛：accounts.type 重命名 account_type、protocol 两列与 protocols/protocol_endpoint_families 旧表退役",
			Target:                upgradepipeline.TargetPrimary,
			Destructive:           true,
			RequiredBeforeStartup: true,
			ImplVersion:           1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return accountFinalConvergenceSatisfied(ctx, primaryDSN)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				return applyAccountFinalConvergence(ctx, primaryDSN)
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				satisfied, err := accountFinalConvergenceSatisfied(ctx, primaryDSN)
				if err != nil {
					return err
				}
				if satisfied {
					return nil
				}
				// 逐项给出可归因失败（与 Satisfied 同一谓词来源）。
				for _, column := range []string{"type", "protocol_code", "protocol_version"} {
					exists, err := columnExists(ctx, primaryDSN, "juhe_business", "accounts", column)
					if err != nil {
						return err
					}
					if exists {
						return fmt.Errorf("revision 38 收敛未完成：accounts.%s 列仍存在", column)
					}
				}
				if exists, err := columnExists(ctx, primaryDSN, "juhe_business", "accounts", "account_type"); err != nil {
					return err
				} else if !exists {
					// revision 39 已把 account_type 与 OAuth 三列一并退役。postflight
					// 在 rev39 之后仍会逐个 Verify 历史步骤，此时按 rev39 终态谓词
					// 核验（同一事务内后续 revision 取代前序完成态，属预期形态）。
					if verifyErr := verifyAccountTypeDimensionRetirement(ctx, primaryDSN); verifyErr != nil {
						return fmt.Errorf("revision 38 在 revision 39 终态下核验失败: %w", verifyErr)
					}
					return nil
				}
				for _, table := range []string{"protocols", "protocol_endpoint_families"} {
					exists, err := tableExists(ctx, primaryDSN, "juhe_business", table)
					if err != nil {
						return err
					}
					if exists {
						return fmt.Errorf("revision 38 收敛未完成：juhe_business.%s 表仍存在", table)
					}
				}
				return errors.New("revision 38 完成态谓词未满足")
			},
		},
		{
			// PLAN-20261130T030430596Z（2026-11-30 用户裁决）：OAuth 账户退场、
			// account_type 维度删除。Destructive=true：单事务删除非 API Key 测试
			// 任务与 OAuth 快照/设置残留、清空两张可重建可用性投影缓存、DROP
			// accounts 四列 + account_test_tasks/投影表类型列、DROP 两枚类型查找
			// 索引、重建四条去谓词部分索引、收窄 account_usage_snapshots.kind
			// CHECK，并同事务替换可用性 dirty 触发器函数。RequiredBeforeStartup=
			// true：新二进制读写面不再认识类型/OAuth 列，expand blocked，必须
			// --phase=all 停写窗口执行。Preflight 对非 API Key 账户、OAuth 残留
			// 与 glm_coding_openai_v1 连接行硬阻断（零写入）；DROP 不可回滚，
			// 执行前必须完成可恢复备份。Satisfied/Verify 同源
			//（accountTypeRetirementProblems）；fresh 库 bootstrap 保留 rev38
			// 形状，由本步骤收敛。
			Revision: 39, ID: accountTypeRetirementStepID,
			Title:                 "账户类型维度与 OAuth 列退役",
			Target:                upgradepipeline.TargetPrimary,
			Destructive:           true,
			RequiredBeforeStartup: true,
			ImplVersion:           1,
			Preflight: func(ctx context.Context, _ upgradepipeline.Env) error {
				return accountTypeRetirementPreflight(ctx, primaryDSN)
			},
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return accountTypeRetirementSatisfied(ctx, primaryDSN)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				return applyAccountTypeDimensionRetirement(ctx, primaryDSN)
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				return verifyAccountTypeDimensionRetirement(ctx, primaryDSN)
			},
		},
		{
			// 账户协议面选择改造（PLAN-20261130T145141056129Z，2026-11-30 用户
			// 裁决）：accounts.protocol_face 加法列（NULL = 不锁定/全部面）。
			// 纯加法、无数据步骤：不迁数据、不回填，存量行保持 NULL；ADD
			// COLUMN 可空无默认是元数据级变更，可在线执行，故不标
			// Destructive / RequiredBeforeStartup——旧二进制把 NULL 读作全部
			// 面，回滚 = 二进制级。Satisfied/Verify 同源（列 + 具名 CHECK
			// 在位）；fresh 建表与 ensure-schema 守卫 ALTER 已含同形，fresh
			// 库 Satisfied 即真（adopt）。
			Revision: 40, ID: accountProtocolFaceStepID,
			Title:       "账户协议面锁定加法列（accounts.protocol_face，NULL = 全部面）",
			Target:      upgradepipeline.TargetPrimary,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return accountProtocolFaceSatisfied(ctx, primaryDSN)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				return applyAccountProtocolFace(ctx, primaryDSN)
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				return verifyAccountProtocolFace(ctx, primaryDSN)
			},
		},
		{
			// 账户协议单选与协议全名（PLAN-20261201T020000000Z，2026-12-01 用户
			// 裁决）：protocol_face 全表 NOT NULL。2026-12-02 revision 42 起
			// protocol_face 是测试协议、账户可声明多个协议面：Apply 只清洗词表外
			// mode 并补齐测试协议面能力集，不收窄多协议面声明；Verify 判据须
			// 覆盖运行时全部合法写法（见步骤注释）。
			// Destructive=true：face 回填、mode 清洗与 SET NOT NULL 不可回滚；
			// RequiredBeforeStartup=true：新二进制写链必填 face、旧二进制写 NULL
			// 会被 NOT NULL 拒绝，expand blocked，必须 --phase=all 停写窗口执行
			// 并先完成可恢复备份。Preflight 对全部账户（含软删除行）零写入硬
			// 校验推导能力；Satisfied 结构 + 无 NULL 短路 adopt；Verify 再做逐
			// 账户 mode/凭据影子/检查形态复核。fresh 库建表即目标形状，accounts
			// 表缺席在 Satisfied 中视为满足（与 rev40 空库 adopt 同口径）。
			// Title 参与账本 checksum（sha256(step_id|revision|target|title|
			// destructive)，升级兼容与迁移账本设计 §7.4），已执行库的账本行钉住
			// 原文，禁止改写——其中「mode 收窄」描述的是 2026-12-01 原始执行的
			// 历史行为，现行终态以本注释与执行器包注释为准。
			// ImplVersion 2（2026-12-05 revision 44 同批提升）：T301 生产取证
			// 证实部分影子漂移库在旧判据下 adopt 后无法通过现行 Verify 判据
			//（BUG-0378 rev41 判据对齐修正后的区间判据）；提升 ImplVersion 让
			// 引擎对已 adopt 库重求值，Satisfied 与 Verify 同判据（§7.4：Verify
			// 通过 = 终态达成 → 保持 adopt；不通过 → 重跑 Apply 自愈）。提升后
			// expand 相对 RequiredBeforeStartup 破坏性步骤 blocked，发布必须
			// 走 --phase=all 停写窗口（与本步骤原始发布口径一致）。
			Revision: 41, ID: accountSingleProtocolStepID,
			Title:                 "账户协议单选：protocol_face 全表必填（存量回填 + mode 收窄 + SET NOT NULL）",
			Target:                upgradepipeline.TargetPrimary,
			Destructive:           true,
			RequiredBeforeStartup: true,
			ImplVersion:           2,
			Preflight: func(ctx context.Context, _ upgradepipeline.Env) error {
				return accountSingleProtocolPreflight(ctx, primaryDSN, secret)
			},
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return accountSingleProtocolSatisfied(ctx, primaryDSN, secret)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				return applyAccountSingleProtocol(ctx, primaryDSN, secret)
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				return verifyAccountSingleProtocol(ctx, primaryDSN, secret)
			},
		},
		{
			// 通用中转供应商种子（PLAN-20261201T173717314Z，2026-12-02 用户
			// 裁决）：管理面新建账户缺省使用 generic，vendors.generic 必须
			// 存在以满足外键与供应商读取面。纯种子步骤：无结构变更、可在线
			// 执行，不标 Destructive / RequiredBeforeStartup；Satisfied 短路
			// adopt，Apply 恢复式幂等 upsert，Verify 与 Satisfied 同源。
			Revision: 42, ID: genericVendorSeedStepID,
			Title:       "通用中转供应商种子（vendors.generic）",
			Target:      upgradepipeline.TargetPrimary,
			ImplVersion: 1,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return genericVendorSeedSatisfied(ctx, primaryDSN)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				return applyGenericVendorSeed(ctx, primaryDSN)
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				return verifyGenericVendorSeed(ctx, primaryDSN)
			},
		},
		{
			// 账户列表模型系列筛选与 vendor_code 退役设计（2026-12-08 用户
			// 裁决）：accounts.vendor_code 列与一致性 CHECK / FK 退役，连接身份
			// 唯一载体为 connection_driver_code。Destructive=true：
			// RequiredBeforeStartup=true 的理由见步骤段落注释——新写链不写
			// vendor_code（CHECK 未删时 INSERT 必失败），旧二进制删列后因
			// contracts v32 清单 fail-fast，两向都强制先 upgrade 后换二进制。
			// 无数据迁移（列值与 driver 恒等，零信息丢失）；DROP 不可回滚，
			// 执行前必须完成可恢复备份。Satisfied 结构 + 空 schema 未满足；
			// Verify 三向复核（列/CHECK/触发器函数源码）。
			Revision: 45, ID: accountsVendorCodeDropStepID,
			Title:                 "账户供应商维度退场：accounts.vendor_code 列退役（连接身份由 connection_driver_code 承载）",
			Target:                upgradepipeline.TargetPrimary,
			Destructive:           true,
			RequiredBeforeStartup: true,
			ImplVersion:           1,
			// DROP 目标声明（2026-12-08 扩展）：步骤型 DROP 不在 ensure 清单，
			// print-destructive-targets 据此合并披露、发布窗按宿主表整表定向
			// 备份（列级数据随表转储；--dsn 列级探测在已删列库上过滤为零）。
			DestructiveTargets: []schema.DestructiveTarget{
				{Schema: "juhe_business", Table: "accounts", Column: "vendor_code"},
			},
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return accountsVendorCodeDropSatisfied(ctx, primaryDSN)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				return applyAccountsVendorCodeDrop(ctx, primaryDSN)
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				return verifyAccountsVendorCodeDrop(ctx, primaryDSN)
			},
		},
		{
			// 模型检测综合计分与单档检测设计（2026-12-17/18 用户裁决）：模型
			// 检测收敛为单一 standard 档、超时处罚开关退役、可信对比退役——
			// juhe_business 三表去 profile（策略/计划两表连 timeout_penalty_
			// enabled）、juhe_j3b 两表去 profile（健康小时表）与
			// trusted_comparison_*（runs 表）。Destructive=true：
			// RequiredBeforeStartup=true 的理由同 rev45——新写链不再写这些列，
			// 旧二进制删列后因 contracts v35 列清单 fail-fast，两向都强制先
			// upgrade 后换二进制。无数据迁移（历史 JSON 原样保留，不回填）；
			// DROP 不可回滚，执行前必须完成可恢复备份。Satisfied 结构 + 空
			// schema 未满足（rev45 同款）；Verify 结构判据复核（列 + 其上 CHECK
			// 均不存在）。
			Revision: 49, ID: modelCheckCompositeSingleProfileStepID,
			Title:                 "模型检测单档与超时开关退役：8 列退役（档位 profile ×4、timeout_penalty_enabled ×2、trusted_comparison ×2，model_check_runs.profile 保留作历史判别列）",
			Target:                upgradepipeline.TargetPrimary,
			Destructive:           true,
			RequiredBeforeStartup: true,
			ImplVersion:           1,
			// DROP 目标声明（rev45 同款）：步骤型 DROP 不在 ensure 清单，
			// print-destructive-targets 据此合并披露、发布窗按宿主表整表定向
			// 备份（列级数据随表转储；--dsn 列级探测在已删列库上过滤为零）。
			DestructiveTargets: modelCheckCompositeDropTargets,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				return modelCheckCompositeSingleProfileSatisfied(ctx, primaryDSN)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				return applyModelCheckCompositeSingleProfile(ctx, primaryDSN)
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				return verifyModelCheckCompositeSingleProfile(ctx, primaryDSN)
			},
		},
		{
			// 代理池关系反转批（2026-12-18 用户裁决）：存量直连代理绑定账户
			// 迁移为共享单成员代理池。Destructive=true + RequiredBeforeStartup=true：
			// 数据改写（账户绑定/家庭共享配置/新建池成员租约）不可回滚，且新
			// 二进制只消费池绑定，必须停写窗口 + 全量备份后以 contract/all 相位
			// 执行（expand blocked）。Preflight 阻断项 fail-closed、报告项人工
			// 复核；Apply 单事务、无映射表、重跑幂等；Satisfied/Verify 双态并
			// 校验终态不变式。本步骤无 DROP 目标（数据改写依赖全量备份）。
			Revision: directproxymigration.Revision50, ID: directproxymigration.StepID50,
			Title:                 directproxymigration.StepTitle50,
			Target:                upgradepipeline.TargetPrimary,
			Destructive:           true,
			RequiredBeforeStartup: true,
			ImplVersion:           directproxymigration.ImplVersion,
			Preflight: func(ctx context.Context, _ upgradepipeline.Env) error {
				db, err := openPG(primaryDSN)
				if err != nil {
					return err
				}
				defer db.Close()
				report, preflightErr := directproxymigration.Rev50Preflight(ctx, db)
				fmt.Fprintf(os.Stderr, "%s\n", report.FormatReport())
				return preflightErr
			},
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return false, err
				}
				defer db.Close()
				return directproxymigration.Rev50Satisfied(ctx, db)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return nil, err
				}
				defer db.Close()
				report, applyErr := directproxymigration.Rev50Apply(ctx, db)
				detail := upgradepipeline.Detail(report.Detail())
				if applyErr != nil {
					return detail, applyErr
				}
				fmt.Fprintf(os.Stderr, "revision 50 账户直连代理迁移完成：创建单成员池 %d、成员 %d、迁移账户 %d（软删 %d）、租约 %d、改写家庭 %d（软删 %d）\n",
					report.PoolsCreated, report.MembersCreated, report.AccountsMigrated, report.SoftDeletedAccountsMigrated,
					report.LeasesUpserted, report.FamiliesRewritten, report.SoftDeletedFamiliesRewritten)
				return detail, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				db, err := openPG(primaryDSN)
				if err != nil {
					return err
				}
				defer db.Close()
				return directproxymigration.Rev50Verify(ctx, db)
			},
		},
		{
			// 代理池关系反转批（2026-12-18 用户裁决）：账户直连代理绑定退役。
			// Destructive=true + RequiredBeforeStartup=true：删除旧绑定列及其
			// 互斥 CHECK、外键、索引，同事务重装可用性 dirty 触发器组与代理池
			// dirty 触发器组（fresh 单源文本）；不可回滚，必须全量备份 + 停写
			// 窗口执行。DROP 目标由 directproxymigration.DestructiveTargets 动态
			// 披露（步骤型 DROP 不在 ensure 清单）。
			Revision: directproxymigration.Revision51, ID: directproxymigration.StepID51,
			Title:                 directproxymigration.StepTitle51,
			Target:                upgradepipeline.TargetPrimary,
			Destructive:           true,
			RequiredBeforeStartup: true,
			ImplVersion:           directproxymigration.ImplVersion,
			DestructiveTargets:    directproxymigration.DestructiveTargets,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return false, err
				}
				defer db.Close()
				return directproxymigration.Rev51Satisfied(ctx, db)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return nil, err
				}
				defer db.Close()
				result, applyErr := directproxymigration.Rev51Apply(ctx, db)
				detail := upgradepipeline.Detail(result.Detail())
				if applyErr != nil {
					return detail, applyErr
				}
				fmt.Fprintf(os.Stderr, "revision 51 账户直连代理绑定退役：列/CHECK/外键/索引已清理，dirty 触发器组已重装\n")
				return detail, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				db, err := openPG(primaryDSN)
				if err != nil {
					return err
				}
				defer db.Close()
				return directproxymigration.Rev51Verify(ctx, db)
			},
		},
		{
			// 独立池健康探测退役（2026-12-19 用户裁决「代理池不应该有自己的
			// 检查，有代理检查就够了」）：删除 proxy_profiles 三条池健康投影列
			// 与到期索引，代理检测统一门（可分配 = 成员启用 + 代理启用 +
			// test_status IS DISTINCT FROM 'failed'）。Destructive=true +
			// RequiredBeforeStartup=true：DROP COLUMN 不可回滚，且新二进制按
			// 新谓词消费 test_status、旧二进制删列后因 contracts v37 列清单
			// fail-fast——两向都强制先 upgrade 后换二进制（停写窗口 + 定向/
			// 全量备份）。单事务先重装 fresh 单源文本 proxy-pool-dirty-triggers
			// 再 DROP（删除列时旧触发器不再引用待删列），失败整体回滚。
			// Preflight 只读统计 failed 档案/涉及池数与全成员不可分配启用池及
			// 其绑定账户数：统计不阻断（failed 不可分配为用户已确认语义），
			// 查询错误 fail-closed。
			Revision: poolhealthretirement.Revision52, ID: poolhealthretirement.StepID52,
			Title:                 poolhealthretirement.StepTitle52,
			Target:                upgradepipeline.TargetPrimary,
			Destructive:           true,
			RequiredBeforeStartup: true,
			ImplVersion:           poolhealthretirement.ImplVersion,
			DestructiveTargets:    poolhealthretirement.DestructiveTargets,
			Preflight: func(ctx context.Context, _ upgradepipeline.Env) error {
				db, err := openPG(primaryDSN)
				if err != nil {
					return err
				}
				defer db.Close()
				report, preflightErr := poolhealthretirement.Rev52Preflight(ctx, db)
				fmt.Fprintf(os.Stderr, "%s\n", report.FormatReport())
				return preflightErr
			},
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return false, err
				}
				defer db.Close()
				return poolhealthretirement.Rev52Satisfied(ctx, db)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return nil, err
				}
				defer db.Close()
				result, applyErr := poolhealthretirement.Rev52Apply(ctx, db)
				detail := upgradepipeline.Detail(result.Detail())
				if applyErr != nil {
					return detail, applyErr
				}
				fmt.Fprintf(os.Stderr, "revision 52 代理池健康探测退役：到期索引与池健康三列已清理（DROP 语句执行 %d 条），dirty 触发器已重装\n",
					result.ColumnsDropped)
				return detail, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				db, err := openPG(primaryDSN)
				if err != nil {
					return err
				}
				defer db.Close()
				return poolhealthretirement.Rev52Verify(ctx, db)
			},
		},
		{
			// 定时检查两档间隔与连续不达标处罚批（PLAN-20261222T100413130Z，
			// 模型质量定时检查与处罚恢复设计 §6.1、D-052）：model_quality_
			// schedules 四条可空无默认加列（两档间隔 / 处罚次数阈值 / 连续
			// 不达标计数）与五个具名 CHECK。纯加法 + 回填：不删列、不改类型，
			// 回填只改未回填行且两档取 GREATEST(interval_minutes, 5)（原间隔
			// 不足 5 的存量抬到 5，存储层 CHECK 5..10080 与管理面下限对齐），
			// 失败整体回滚可重跑——故不标 Destructive / RequiredBeforeStartup（先例
			// revision 40 的在线幂等加法口径）；旧二进制对新列写 NULL 由新
			// 二进制计划领取侧失败暴露，发布口径为停写窗口，不靠步骤标记
			// 强制。Satisfied 在表或四列缺席时返回未满足而不报错（计划期求值
			// 先于加法相，库还是 N-1 形状，报错会让 --dry-run 都过不了）；
			// 与 Verify 同源：四列 + 五 CHECK 在位且无 NULL 行。fresh 建表即
			// 目标形状，Satisfied 即真（adopt）。interval_minutes 本发布批次
			// 保留不读不写，下一发布批次由破坏相删除（D-060）。
			Revision: qualityscheduletieredinterval.Revision53, ID: qualityscheduletieredinterval.StepID53,
			Title:       qualityscheduletieredinterval.StepTitle53,
			Target:      upgradepipeline.TargetPrimary,
			ImplVersion: qualityscheduletieredinterval.ImplVersion,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return false, err
				}
				defer db.Close()
				return qualityscheduletieredinterval.Rev53Satisfied(ctx, db)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return nil, err
				}
				defer db.Close()
				result, applyErr := qualityscheduletieredinterval.Rev53Apply(ctx, db)
				detail := upgradepipeline.Detail(result.Detail())
				if applyErr != nil {
					return detail, applyErr
				}
				fmt.Fprintf(os.Stderr, "revision 53 定时检查两档间隔与连续不达标处罚：四列与五个 CHECK 已在位，回填 %d 行（其中原间隔不足 5 共 %d 行，抬到 5 分钟）\n",
					result.BackfilledRows, result.LegacyIntervalBelow5)
				return detail, nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				db, err := openPG(primaryDSN)
				if err != nil {
					return err
				}
				defer db.Close()
				return qualityscheduletieredinterval.Rev53Verify(ctx, db)
			},
		},
		{
			// 账户模型健康首版只落当前事实与验证任务所需的最小元数据。
			// 不记录请求/响应正文，也不建立历史检测表。该步骤为加法形状，
			// 先于新 gateway 读取接口启动，失败时保持 fail-closed。
			Revision: modelhealthstate.Revision54, ID: modelhealthstate.StepID54,
			Title: modelhealthstate.StepTitle54, Target: upgradepipeline.TargetPrimary,
			RequiredBeforeStartup: true, ImplVersion: modelhealthstate.ImplVersion,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return false, err
				}
				defer db.Close()
				return modelhealthstate.Rev54Satisfied(ctx, db)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return nil, err
				}
				defer db.Close()
				result, applyErr := modelhealthstate.Rev54Apply(ctx, db)
				if applyErr != nil {
					return upgradepipeline.Detail(result), applyErr
				}
				return upgradepipeline.Detail(result), nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				db, err := openPG(primaryDSN)
				if err != nil {
					return err
				}
				defer db.Close()
				return modelhealthstate.Rev54Verify(ctx, db)
			},
		},
		{
			Revision: qualitytargets.Revision55, ID: qualitytargets.StepID55,
			Title: qualitytargets.StepTitle55, Target: upgradepipeline.TargetPrimary,
			RequiredBeforeStartup: true, ImplVersion: qualitytargets.ImplVersion,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return false, err
				}
				defer db.Close()
				return qualitytargets.Rev55Satisfied(ctx, db)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return nil, err
				}
				defer db.Close()
				result, applyErr := qualitytargets.Rev55Apply(ctx, db)
				if applyErr != nil {
					return upgradepipeline.Detail(result), applyErr
				}
				return upgradepipeline.Detail(result), nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				db, err := openPG(primaryDSN)
				if err != nil {
					return err
				}
				defer db.Close()
				return qualitytargets.Rev55Verify(ctx, db)
			},
		},
		{
			Revision: modelhealthhourly.Revision56, ID: modelhealthhourly.StepID56,
			Title: modelhealthhourly.StepTitle56, Target: upgradepipeline.TargetPrimary,
			RequiredBeforeStartup: true, ImplVersion: modelhealthhourly.ImplVersion,
			Satisfied: func(ctx context.Context, _ upgradepipeline.Env) (bool, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return false, err
				}
				defer db.Close()
				return modelhealthhourly.Rev56Satisfied(ctx, db)
			},
			Apply: func(ctx context.Context, _ upgradepipeline.Env) (upgradepipeline.Detail, error) {
				db, err := openPG(primaryDSN)
				if err != nil {
					return nil, err
				}
				defer db.Close()
				result, applyErr := modelhealthhourly.Rev56Apply(ctx, db)
				if applyErr != nil {
					return upgradepipeline.Detail(result), applyErr
				}
				return upgradepipeline.Detail(result), nil
			},
			Verify: func(ctx context.Context, _ upgradepipeline.Env) error {
				db, err := openPG(primaryDSN)
				if err != nil {
					return err
				}
				defer db.Close()
				return modelhealthhourly.Rev56Verify(ctx, db)
			},
		},
	}
}
