// backfill-usage-scope-prefix 在停写窗口内重建滚动累计前缀。
//
// 该命令只写 juhe_stats.usage_scope_daily_prefix 与脏表，不触碰业务事实；
// 由于回填会先清空前缀，必须要求 --stop-write-confirmed，避免 gateway/jobs
// 正在读取或写入统计面。回填会清空统计今日及以前、且没有未来日桶的脏标记；
// 晚于今日的脏标记，以及同时含今日与未来日桶的 scope（最小日期可能落在今日）
// 全部保留，等未来日期成为今日后再刷新。回填完成后执行完整性/漂移检查，
// 失败以非零退出。
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/upgradepipeline"
	"github.com/huanminabc/juhe-ai/backend-go-platform/statsprefix"
)

func runBackfillUsageScopePrefixCommand(argv []string) int {
	fs := flag.NewFlagSet("juhe-ai-maintenance backfill-usage-scope-prefix", flag.ContinueOnError)
	dsn := fs.String("dsn", "", "postgres URL of the primary database (required)")
	stopWrite := fs.Bool("stop-write-confirmed", false, "confirm gateway/jobs are stopped (required)")
	timezoneName := fs.String("timezone", "", "override usageStatsTimezone (IANA name; default reads system_settings)")
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if strings.TrimSpace(*dsn) == "" {
		fmt.Fprintln(os.Stderr, "backfill-usage-scope-prefix 需要 --dsn 指向显式的 PostgreSQL URL")
		return 2
	}
	if !*stopWrite {
		fmt.Fprintln(os.Stderr, "正式执行要求 --stop-write-confirmed（停写后执行；命令本身不负责停进程）")
		return 2
	}
	db, err := openPostgresBootstrap(strings.TrimSpace(*dsn))
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 2
	}
	defer db.Close()
	unlock, lockErr := upgradepipeline.AcquireOrchestrationLock(context.Background(), db)
	if lockErr != nil {
		fmt.Fprintf(os.Stderr, "统计前缀回填取升级编排锁失败: %v\n", lockErr)
		return 1
	}
	defer unlock()

	timezone, err := resolvePrefixTimezone(context.Background(), db, *timezoneName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "解析 usageStatsTimezone 失败: %v\n", err)
		return 1
	}
	now := time.Now().In(timezone)
	today := now.Format("2006-01-02")
	updatedAt := now.UTC().Format("2006-01-02T15:04:05.000Z")
	store := statsprefix.NewStore(db)
	result, err := store.Backfill(context.Background(), today, updatedAt)
	if err != nil {
		fmt.Fprintf(os.Stderr, "统计前缀回填失败: %v\n", err)
		return 1
	}
	verification, verifyErr := store.Verify(context.Background(), today)
	if verifyErr != nil {
		fmt.Fprintf(os.Stderr, "统计前缀完整性检查失败: %v\n", verifyErr)
		return 1
	}
	payload := map[string]any{
		"today":            today,
		"timezone":         timezone.String(),
		"scopes":           result.Scopes,
		"rows":             result.Rows,
		"activeScopes":     verification.ActiveScopes,
		"prefixScopes":     verification.PrefixScopes,
		"prefixRows":       verification.PrefixRows,
		"incompleteScopes": verification.MissingAnchors,
		"driftScopes":      verification.DriftScopes,
	}
	encoded, _ := json.Marshal(payload)
	fmt.Println(string(encoded))
	if verification.MissingAnchors != 0 || verification.PrefixScopes < verification.ActiveScopes || verification.DriftScopes != 0 {
		fmt.Fprintf(os.Stderr, "统计前缀完整性检查未通过：active=%d prefix=%d incomplete=%d drift=%d\n",
			verification.ActiveScopes, verification.PrefixScopes, verification.MissingAnchors, verification.DriftScopes)
		return 1
	}
	return 0
}

func resolvePrefixTimezone(ctx context.Context, db *sql.DB, override string) (*time.Location, error) {
	name := strings.TrimSpace(override)
	if name == "" {
		var raw sql.NullString
		err := db.QueryRowContext(ctx, `SELECT value_json FROM juhe_business.system_settings
			WHERE system_account_id = 'sys_admin' AND key = 'usageStatsTimezone' LIMIT 1`).Scan(&raw)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if raw.Valid && strings.TrimSpace(raw.String) != "" {
			if err := json.Unmarshal([]byte(raw.String), &name); err != nil {
				return nil, fmt.Errorf("usageStatsTimezone 非法 JSON: %w", err)
			}
		}
	}
	if strings.TrimSpace(name) == "" {
		name = "Asia/Shanghai"
	}
	return time.LoadLocation(strings.TrimSpace(name))
}
