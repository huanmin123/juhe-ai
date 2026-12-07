// print-destructive-targets 只读披露当前二进制 schema 清单的全部破坏性语句
// 目标（schema.DestructiveTargets()，即本次升级 ensure 破坏相将要 DROP 的
// 对象），供发布流程做定向最小备份。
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
// 带 --dsn 时按库内现状过滤：对每个目标以参数化 to_regclass 探测表是否存在，
// 只输出现存表的行（DROP COLUMN 目标按宿主表判定，整表转储即覆盖列）；任何
// 探测失败以非零退出——「查询失败」不得表现为「零目标」，否则会静默跳过定向
// 备份。deploy.sh 的远端命令串因此不含任何 SQL 与引号字符，只做逐行累积。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

func runPrintDestructiveTargetsCommand(argv []string) int {
	fs := flag.NewFlagSet("juhe-ai-maintenance print-destructive-targets", flag.ContinueOnError)
	dsn := fs.String("dsn", "", "optional postgres URL: filter targets to tables that currently exist in the database (read-only catalog probe; any probe failure exits non-zero)")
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
	targets := schema.DestructiveTargets()
	if trimmedDSN := strings.TrimSpace(*dsn); trimmedDSN != "" {
		db, err := openPostgresBootstrap(trimmedDSN)
		if err != nil {
			fmt.Fprintf(os.Stderr, "print-destructive-targets 连接失败: %v\n", err)
			return 1
		}
		defer db.Close()
		kept := targets[:0]
		for _, target := range targets {
			qualified := target.Table
			if target.Schema != "" {
				qualified = target.Schema + "." + target.Table
			}
			var exists bool
			err := db.QueryRowContext(context.Background(), "SELECT to_regclass($1) IS NOT NULL", qualified).Scan(&exists)
			if err != nil {
				fmt.Fprintf(os.Stderr, "print-destructive-targets 存在性探测失败（%s）: %v\n", qualified, err)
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
