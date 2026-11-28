// The juhe-ai-maintenance storage bootstrap commands (--ensure-schema /
// --seed): the one-shot, operator-invoked counterpart of the Node PostgreSQL
// init script (backend/src/scripts/maintenance/init-postgres-schema.ts:
// applyPostgresSchema + seedPostgresDefaults).
//
// Storage shape (2026-10-24 SQLite 退役, PLAN-20261024T051925945Z B4):
// PostgreSQL over one --dsn is the only form; the six-database SQLite
// ensure/seed arm and the --driver/--paths flag family are deleted.
//
// Exit codes follow the maintenance command contract: 0 success, 2 usage
// errors (missing/invalid flags), 1 runtime failure.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/capabilitydomain"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/upgradepipeline"
)

// storageBootstrapReport is the JSON result printed by both commands.
type storageBootstrapReport struct {
	Driver    string `json:"driver"`
	EnsureRan bool   `json:"ensureRan"`
	SeedRan   bool   `json:"seedRan"`
	// PendingBackfillTables 是固定六目标中 marker 缺失或 status 非 done
	// 的表名清单。ensure 只提示、不扫描事实表或自动迁移；六表均 done
	// 时省略该字段，见成功成本历史回填治理计划 §3.2。
	PendingBackfillTables []string                  `json:"pendingBackfillTables,omitempty"`
	Postgres              *storageBootstrapPostgres `json:"postgres,omitempty"`
}

type storageBootstrapPostgres struct {
	Schema *schema.PGResult     `json:"schema,omitempty"`
	Seed   *schema.PGSeedResult `json:"seed,omitempty"`
}

// seedSecretValue resolves the encryption secret: flag, then JUHE_AI_SECRET.
// An empty result falls back to the Node dev default inside
// schema.SeedOptions; runStorageBootstrap rejects that fallback in production
// before opening the database.
func seedSecretValue(flagValue string) string {
	if strings.TrimSpace(flagValue) != "" {
		return strings.TrimSpace(flagValue)
	}
	return strings.TrimSpace(os.Getenv("JUHE_AI_SECRET"))
}

// runStorageBootstrap implements --ensure-schema / --seed. exitCode follows
// the maintenance contract (0 ok / 1 runtime failure); usage errors are
// rejected by the caller before this runs.
func runStorageBootstrap(ensure, seed bool, dsn, secret string) int {
	parsedDSN := strings.TrimSpace(dsn)
	if parsedDSN == "" {
		fmt.Fprintln(os.Stderr, "--ensure-schema/--seed 需要 --dsn 指向显式的 PostgreSQL URL")
		return 2
	}
	// production 的 --seed 必须显式提供密钥：seed 用该密钥密封默认 API Key，
	// schema.SeedOptions 空值会回落到仓库内公开的开发默认密钥，生产回退等于
	// 让内置凭据可被公开密钥解封。门禁先于开库（用法错误，exit 2）。
	if seed && capabilitydomain.IsProduction() && seedSecretValue(secret) == "" {
		fmt.Fprintln(os.Stderr, "production 环境 --seed 需要 --secret 或 JUHE_AI_SECRET：拒绝回落开发默认密钥")
		return 2
	}
	db, openErr := openPostgresBootstrap(parsedDSN)
	if openErr != nil {
		fmt.Fprintf(os.Stderr, "%v\n", openErr)
		return 2
	}
	defer db.Close()
	// 连接前置检查（T84-5 fail-closed 配套）：取编排锁之前完成首次真实连接，
	// DSN 配置错误（sslmode is invalid 等）在此按 ensure/seed 臂的既有失败
	// 形态上抛（w1_cli 钉死的 stderr 契约）；连接健康后锁层的非竞争失败
	// fail-closed 退出，不再有「无锁继续」路径。此前首个真实连接发生在取锁
	// 的 db.Conn，配置错误曾依赖「锁层无锁继续 + 后续操作报原始错误」到达
	// 契约形态——锁层改为 fail-closed 后该路径不存在，检查前置到锁前。
	pingErr := db.PingContext(context.Background())
	if pingErr != nil {
		if ensure {
			fmt.Fprintf(os.Stderr, "postgres ensure-schema 失败：%v\n", pingErr)
		} else {
			fmt.Fprintf(os.Stderr, "postgres seed 失败：%v\n", pingErr)
		}
		return 1
	}
	// 升级编排互斥锁（升级兼容与迁移账本设计 §9.5）：与 maintenance upgrade
	// 共用 advisorylock.UpgradeOrchestration，防止结构收敛与升级编排并发；
	// 2s 快失败（BUG-0313 同口径），拿不到即退出由操作者重试。
	unlock, lockErr := upgradepipeline.AcquireOrchestrationLock(context.Background(), db)
	if lockErr != nil {
		fmt.Fprintf(os.Stderr, "ensure-schema/seed 取升级编排锁失败: %v\n", lockErr)
		return 1
	}
	defer unlock()
	report := storageBootstrapReport{Driver: "postgres", EnsureRan: ensure, SeedRan: seed}
	report.Postgres = &storageBootstrapPostgres{}
	if ensure {
		schemaResult, ensureErr := schema.EnsurePostgres(context.Background(), db)
		if ensureErr != nil {
			fmt.Fprintf(os.Stderr, "postgres ensure-schema 失败：%v\n", ensureErr)
			return 1
		}
		report.Postgres.Schema = &schemaResult
		// 成功成本历史回填治理（计划 §3.2）：ensure 不自动迁移，仅探测
		// juhe_stats 的回填待办并在结果摘要提示；缺失或非 done 的目标
		// marker 均列为待办，全部 done 才静默；探测失败保留原始错误。
		pending, _, pendingErr := pendingBackfillTables(context.Background(), db, backfillDialect{})
		if pendingErr != nil {
			fmt.Fprintf(os.Stderr, "postgres ensure-schema 后探测回填待办失败：%v\n", pendingErr)
			return 1
		}
		report.PendingBackfillTables = pending
		// 全新空库自动封存（AI 账户能力域拆分 M2）：阶段记录不存在且
		// accounts 无行时按序执行空库 M1→M2 并封存 m2_finalized；记录已存在
		// 或 accounts 非空一律跳过（真实切换必须显式跑迁移命令）。
		if sealErr := sealFreshInstallCapabilityDomain(context.Background(), db); sealErr != nil {
			fmt.Fprintf(os.Stderr, "能力域空库自动封存失败：%v\n", sealErr)
			return 1
		}
		// 调度偏好独立实体（PLAN-20261012T033000000Z）：ensure 臂恢复式
		// 补种内置调度偏好行，保证存量库「升级 = 跑 ensure-schema 即得
		// 内置行」（ensure 臂不执行完整 seed）；与 --seed 链共用同一权威值，
		// 幂等可重入，重复执行不推进 updated_at。
		if seedErr := schema.SeedBuiltinSchedulingPreferencePostgres(context.Background(), db); seedErr != nil {
			fmt.Fprintf(os.Stderr, "postgres ensure-schema 内置调度偏好补种失败：%v\n", seedErr)
			return 1
		}
		// 安全策略实体（API Key 安全策略与出站内容脱敏设计 §4.1，批A 存储）：
		// ensure 臂恢复式补种内置安全策略行，保证存量库「升级 = 跑 ensure-schema
		// 即得内置行」；与 --seed 链共用同一权威值，幂等可重入，重复执行不推进
		// 时间戳。
		if seedErr := schema.SeedBuiltinSecurityPolicyPostgres(context.Background(), db); seedErr != nil {
			fmt.Fprintf(os.Stderr, "postgres ensure-schema 内置安全策略补种失败：%v\n", seedErr)
			return 1
		}
	}
	if seed {
		seedResult, seedErr := schema.SeedPostgresDefaults(context.Background(), db, schema.SeedOptions{Secret: seedSecretValue(secret)})
		if seedErr != nil {
			fmt.Fprintf(os.Stderr, "postgres seed 失败：%v\n", seedErr)
			return 1
		}
		report.Postgres.Seed = &seedResult
	}
	// 结果摘要提示：缺失或非 done 的目标 marker 均为待办。
	if len(report.PendingBackfillTables) > 0 {
		fmt.Fprintf(os.Stderr, "成功成本历史回填提示：存在待回填表（%s），请在维护窗口执行 --apply-success-cost-backfill。\n",
			strings.Join(report.PendingBackfillTables, "、"))
	}
	if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
		fmt.Fprintf(os.Stderr, "encode storage bootstrap report: %v\n", err)
		return 1
	}
	return 0
}

// openPostgresBootstrap mirrors the maintenance PostgreSQL connection contract
// (explicit postgres URL with host, database and role).
func openPostgresBootstrap(rawURL string) (*sql.DB, error) {
	if !strings.HasPrefix(rawURL, "postgres://") && !strings.HasPrefix(rawURL, "postgresql://") {
		return nil, errors.New("--dsn 必须是 postgres:// 或 postgresql:// URL")
	}
	db, err := sql.Open("pgx", rawURL)
	if err != nil {
		return nil, fmt.Errorf("open postgres bootstrap connection: %w", err)
	}
	// 池上限 2 = 编排锁专用连接 1 + 语句执行 1：acquireUpgradeLock 以
	// db.Conn 持会话级 advisory 锁直到进程结束（storage_bootstrap 的 unlock
	// 随 defer 才归还），上限为 1 时锁占满池，EnsurePostgres/seed 的每条
	// ExecContext 将无连接可用且 ctx 无超时，直接 runtime 死锁（P2 端到端
	// 演练实锤，生产 --ensure-schema 每次必死）。语句执行仍串行，DDL 安全
	// 口径不变（历史 legacy_business_import 的 2 连接池为同口径先例，该命令
	// 已于 2026-11-26 退役删除）。
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(2)
	return db, nil
}

// sealFreshInstallCapabilityDomain 在 schema 确保后执行全新空库自动封存
// （AI 账户能力域拆分 M2）：阶段记录不存在且 accounts 无任何行时按序执行
// 空库 M1→M2 并写 m2_finalized；记录已存在或 accounts 非空一律跳过（真实
// 切换必须显式跑迁移命令）。封存成功时向 stderr 输出一行提示，便于操作者
// 在 ensure 输出中确认封存发生。
func sealFreshInstallCapabilityDomain(ctx context.Context, db *sql.DB) error {
	sealed, err := capabilitydomain.SealFreshInstall(ctx, db)
	if err != nil {
		return err
	}
	if sealed {
		fmt.Fprintln(os.Stderr, "全新空库已自动封存 AI 账户能力域阶段记录（m2_finalized）。")
	}
	return nil
}
