// T336/BUG-0386 usage 热表存量分区 aggressive autovacuum 回填（设计基线：
// docs/functions/PostgreSQL与Redis高性能模式设计.md §PostgreSQL 调优基线）。
//
// 背景：juhe_usage.usage_records（PARTITION BY RANGE (created_at)）水位标记
// UPDATE 高频产生死元组，默认 autovacuum_vacuum_scale_factor = 0.2 对按天
// 分区滞后；PG 的 reloptions 不从父表继承到分区，每个分区必须各自设置。
// 范围只含分区（不含父表）：分区父表（relkind='p'）不支持存储参数，实测
// `ALTER TABLE ... SET` 报 42809 cannot specify storage parameters for a
// partitioned table（2026-12-10 dev PG 实测；父表无堆行，autovacuum 实际
// 作用对象就是各分区，设计文档 §PostgreSQL 调优基线已按平台事实同步收窄）。
// 新建分区方向由写入路径 DDL 直接携带同款 WITH
// （shared/platform/usagewriter/partitions.go，maintenance mock 写入路径副本
// mockdata/partitions.go 逐字对齐），本文件只承担存量分区回填方向。
//
// 锁级别事实（2026-12-10 dev PG 实测 pg_locks）：对无既有 reloptions 的表
// 首次 `ALTER ... SET (autovacuum_*)` 取 AccessExclusiveLock（毫秒级元数据
// 锁，阻塞读写；pg_locks 可见 AccessExclusive + ShareUpdateExclusive 双锁），
// 修改已存在选项时才降为 ShareUpdateExclusive（不阻塞读写）。首次回填全部
// 是「新增选项」，每分区一次瞬时 AccessExclusive——回填只能挂在停写或可
// 接受毫秒级元数据锁的执行点，不得进入在线业务写入窗口。
//
// 挂点（两处）：
//   - EnsurePostgres 末尾（pg_schema.go，ensure-schema / mockdata / bootstrap
//     全量入口）；
//   - EnsurePostgresFiltered 的非破坏相尾部（pg_schema_phases.go，非 online
//     且未短路的 upgrade expand 路径）。
//
// 不触发回填的两条路径（均为裁决口径）：
//   - EnsurePostgresFilteredOnline（upgradepipeline 的 upgrade expand
//     --online）：在线窗口有业务写入，不能引入瞬时 AccessExclusive；该库由
//     下一次 ensure-schema 补齐终态（生产单机默认 deploy.sh upgrade 走非
//     online 路径，已覆盖）。
//   - upgradepipeline 的「已最新短路」（pipeline.go：up-to-date 核验在加法相
//     执行之前返回）：短路时不进加法相，自然不进回填（库已最新意味着此前
//     已执行过回填，终态不变）。
//
// 不进 postgresSchemaStatements 语句清单：清单是 Node dump 数据文件且
// goldenPostgresSchemaStatementCount（pg_schema_test.go）钉住总数；也不注册
// 为迁移步骤——revision 递增的触发条件是「DDL 语句清单或步骤注册表的任何
// 变化」（docs/functions/升级兼容与迁移账本设计.md §171；纯代码不变更不
// 递增），本函数是加法式幂等 ensure（ALTER ... SET 可重复执行），不触两者。
package schema

import (
	"context"
	"database/sql"
	"fmt"
)

// usageRecordsAutovacuumReloptionsText 与 shared/platform/usagewriter/
// partitions.go 的 usageRecordAutovacuumReloptions 逐字对齐（同值同序），
// 数值参数接受裸数字字面量；不动 cost_delay / cost_limit。改动必须与
// usagewriter 侧两处同步。
const usageRecordsAutovacuumReloptionsText = "autovacuum_vacuum_scale_factor = 0.05" +
	", autovacuum_vacuum_threshold = 5000" +
	", autovacuum_analyze_scale_factor = 0.02"

// ensureUsageRecordsAutovacuumReloptions 对 pg_inherits 枚举的全部存量分区
// 逐个执行幂等 ALTER TABLE ... SET (...)。分区枚举实时查询，空分区集是
// no-op（fresh 库父表由语句清单建表但无参数可设）。重复执行结果不变（幂等）。
// 每条 ALTER 经 execPostgresStatementWithLockRetry 执行：回填 ALTER 与
// ensure-schema 语句同为独立隐式事务且自带幂等护栏（可重复执行），满足
// pg_lock_retry.go 的语句级重试前提（40P01/55P03/57014 瞬时锁冲突按指数
// 退避重试），形态与 EnsurePostgres 链其余语句一致。
func ensureUsageRecordsAutovacuumReloptions(ctx context.Context, db *sql.DB) error {
	// quote_ident 拼接全限定名：不依赖会话 search_path，regclass::text 的
	// 限定行为随 search_path 变化不可靠。
	const partitionQuery = `
    SELECT quote_ident(n.nspname) || '.' || quote_ident(c.relname)
      FROM pg_class c
      JOIN pg_namespace n ON n.oid = c.relnamespace
      JOIN pg_inherits i ON i.inhrelid = c.oid
     WHERE i.inhparent = 'juhe_usage.usage_records'::regclass
     ORDER BY 1`
	rows, err := db.QueryContext(ctx, partitionQuery)
	if err != nil {
		return fmt.Errorf("enumerate usage_records 分区: %w", err)
	}
	partitions := []string{}
	for rows.Next() {
		var qualified string
		if err := rows.Scan(&qualified); err != nil {
			rows.Close()
			return fmt.Errorf("scan usage_records 分区名: %w", err)
		}
		partitions = append(partitions, qualified)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate usage_records 分区: %w", err)
	}
	rows.Close()
	for _, partition := range partitions {
		alter := `ALTER TABLE ` + partition + ` SET (` +
			usageRecordsAutovacuumReloptionsText + `)`
		if err := execPostgresStatementWithLockRetry(ctx, db, alter, alter); err != nil {
			return fmt.Errorf("set usage_records 分区 %s autovacuum reloptions: %w", partition, err)
		}
	}
	return nil
}
