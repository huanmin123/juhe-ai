// print-destructive-targets 只读披露当前二进制 schema 清单与升级步骤声明的
// 全部破坏性语句目标，供发布流程做定向最小备份：
//
//   - ensure 清单目标：schema.DestructiveTargets()（本次升级 ensure 破坏相
//     将要 DROP 的对象，构建期规则解析）；
//   - 步骤声明目标：upgradepipeline.Step.DestructiveTargets（步骤 Apply 是
//     Go 代码、无法构建期解析，破坏性步骤声明式登记；2026-12-08 rev45
//     accounts.vendor_code 起）。
//
// 2026-12-07 备份策略用户裁决：发布窗默认「能不备份就不备份」——日常安全网
// 依赖每日主动拉取的核心业务备份，发布窗只对待销毁目标做定向最小备份；全量
// 备份须显式授权（deploy.sh 侧 JUHE_AI_DEPLOY_FULL_BACKUP=1）。本命令是该
// 策略的取数来源，随发布镜像在停写窗口内执行。
//
// 输出格式为逐行空格分隔三元组 `schema table column`（DROP TABLE 目标列名
// 为空，行尾只有两字段），无目标时 stdout 为空。选空格分隔而非 JSON，是
// 因为唯一消费方 deploy.sh 在远端 `bash -c '<单引号包裹>'` 内逐行 read 解析，
// 单引号包裹禁止命令串出现任何单引号字符，JSON 引号链在两层引号下过度脆弱。
//
// 带 --dsn 时按库内现状过滤：表级目标以参数化 to_regclass 探测表是否存在；
// 列级目标以 information_schema.columns 探测列是否存在（列已删 = 该步骤已
// 执行，零目标；表存在不代表列还在——2026-12-08 精确化，旧口径按宿主表判定
// 会让已升级库每次发布白备份整表）。任何探测失败以非零退出——「查询失败」
// 不得表现为「零目标」，否则会静默跳过定向备份。deploy.sh 的远端命令串因此
// 不含任何 SQL 与引号字符，只做逐行累积。
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

func runPrintDestructiveTargetsCommand(argv []string) int {
	fs := flag.NewFlagSet("juhe-ai-maintenance print-destructive-targets", flag.ContinueOnError)
	dsn := fs.String("dsn", "", "optional postgres URL: filter targets to objects that currently exist in the database (read-only catalog probe; any probe failure exits non-zero)")
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "print-destructive-targets 不接受位置参数")
		return 2
	}
	targets := allDestructiveTargets()
	if trimmedDSN := strings.TrimSpace(*dsn); trimmedDSN != "" {
		db, err := openPostgresBootstrap(trimmedDSN)
		if err != nil {
			fmt.Fprintf(os.Stderr, "print-destructive-targets 连接失败: %v\n", err)
			return 1
		}
		defer db.Close()
		kept := targets[:0]
		for _, target := range targets {
			exists, err := destructiveTargetExists(context.Background(), db, target)
			if err != nil {
				fmt.Fprintf(os.Stderr, "print-destructive-targets 存在性探测失败（%s.%s.%s）: %v\n", target.Schema, target.Table, target.Column, err)
				return 1
			}
			if exists {
				kept = append(kept, target)
			}
		}
		targets = kept
	}
	for _, target := range targets {
		if target.Column == "" {
			fmt.Fprintf(os.Stdout, "%s %s\n", target.Schema, target.Table)
			continue
		}
		fmt.Fprintf(os.Stdout, "%s %s %s\n", target.Schema, target.Table, target.Column)
	}
	return 0
}

// allDestructiveTargets 合并 ensure 清单目标与升级步骤声明目标（去重，保持
// 先清单后步骤的稳定序）。upgradeSteps 构造步骤只建立结构体与闭包，无 IO
// 副作用，空 DSN/secret 可安全传入。
func allDestructiveTargets() []schema.DestructiveTarget {
	targets := append([]schema.DestructiveTarget{}, schema.DestructiveTargets()...)
	seen := make(map[string]bool, len(targets))
	for _, target := range targets {
		seen[destructiveTargetKey(target)] = true
	}
	for _, step := range upgradeSteps("", "") {
		for _, target := range step.DestructiveTargets {
			key := destructiveTargetKey(target)
			if seen[key] {
				continue
			}
			seen[key] = true
			targets = append(targets, target)
		}
	}
	return targets
}

func destructiveTargetKey(target schema.DestructiveTarget) string {
	return target.Schema + "\x00" + target.Table + "\x00" + target.Column
}

// destructiveTargetExists 按库内现状探测销毁目标是否仍需备份：列级目标探测
// 列存在性（表存在但列已删 = 已升级，零目标）；表级目标探测表存在性。
func destructiveTargetExists(ctx context.Context, db *sql.DB, target schema.DestructiveTarget) (bool, error) {
	if strings.TrimSpace(target.Column) != "" {
		var exists bool
		err := db.QueryRowContext(ctx,
			`SELECT EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_schema = $1 AND table_name = $2 AND column_name = $3)`,
			target.Schema, target.Table, target.Column).Scan(&exists)
		return exists, err
	}
	qualified := target.Table
	if target.Schema != "" {
		qualified = target.Schema + "." + target.Table
	}
	var exists bool
	err := db.QueryRowContext(ctx, "SELECT to_regclass($1) IS NOT NULL", qualified).Scan(&exists)
	return exists, err
}
