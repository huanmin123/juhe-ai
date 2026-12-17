package modelcheckowner

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestProductionSQLTemplatesMatchColumnLists 是 2026-12-18 dev 实测发现的回归守卫：
// CreateRun/CreateFailedRun 在 revision 49 删除 trusted_comparison 两列后，
// 列清单与参数同步缩短，但 VALUES 模板里的 `?` 串未同步，导致真实 PG 解析报
// SQLSTATE 42601（INSERT has more expressions than target columns），所有运行
// 创建路径 500（单元测试与 sqlmock 均不校验真实 SQL 形状，该缺陷由 dev 冒烟
// 抓出）。
//
// 2026-12-18 第三轮复审重写：旧版只对单一反引号字面量做正则匹配并跳过
// _test.go，而本包生产模板普遍是 `+` 拼接（INSERT INTO `+s.table(...)+`）、
// 夹具回归点在 _test.go，旧守卫实际 checked=0 形同虚设。新版改为：
//  1. go/parser + go/ast 解析本包目录下全部 .go 文件（含 _test.go）；
//  2. 递归展平 BinaryExpr(+) 拼接链——字符串 BasicLit 贡献字面内容，其余
//     操作数（s.table("x")、a.placeholders(22)、fmt 调用等）贡献一个
//     %EXPR% 标记 token；不在任何拼接链上的独立字符串字面量（切片元素、
//     单字面量 Exec 实参——夹具 INSERT 的主要形态）单独扫描；
//  3. 每个展平片段：含 "INSERT INTO" 且解析出 "(列) VALUES (元组)" 形状
//     的，断言列数 == VALUES 顶层元素数（`?` 与字面量各计一元素）；
//     VALUES 或列清单含 %EXPR% 的按「动态构造、无法静态核对」计为
//     dynamicSkipped 并列出；含 INSERT INTO+VALUES 却解析不出形状的
//     （截断模板）直接报错；只有 INSERT INTO 没有 VALUES 的片段（如
//     failpoint 前缀 arm("INSERT INTO <表>")、INSERT..SELECT）不是
//     VALUES 形状模板，计数跳过并记录，不静默。
//  4. 内建灵敏度自检：两个修复前回归形态的计数器例子必须触发扫描错误，
//     防止扫描逻辑本身退化成空转。
func TestProductionSQLTemplatesMatchColumnLists(t *testing.T) {
	stats := collectSQLTemplateIssues(".")
	for _, issue := range stats.issues {
		t.Error(issue)
	}
	for _, line := range stats.dynamicList {
		t.Logf("dynamicSkipped: %s", line)
	}
	if stats.checked == 0 {
		t.Fatal("未扫描到任何可静态核对的 INSERT 模板，守卫失效（请检查扫描逻辑）")
	}
	t.Logf("checked=%d dynamicSkipped=%d noValuesSkipped=%d issues=%d",
		stats.checked, stats.dynamicSkipped, stats.noValuesSkipped, len(stats.issues))
	if total := stats.checked + stats.dynamicSkipped; total < minVerifiableSQLTemplates {
		t.Errorf("可核对模板总数 checked+dynamicSkipped=%d 低于下限 %d，扫描覆盖面退化", total, minVerifiableSQLTemplates)
	}

	// 灵敏度自检：走与真实扫描完全相同的 scanFragment 通路，两个修复前
	// 的回归形态必须各自触发至少一条扫描错误。
	for i, frag := range sensitivityFragments() {
		var probe sqlTemplateStats
		scanFragment(token.Position{Filename: "sensitivity-selfcheck", Line: i + 1}, frag, &probe)
		if len(probe.issues) == 0 {
			t.Errorf("灵敏度自检失败：计数器例子 #%d 未触发任何扫描错误，扫描逻辑已退化", i+1)
		} else {
			t.Logf("sensitivity #%d caught: %s", i+1, probe.issues[0])
		}
	}
}

// minVerifiableSQLTemplates 是 checked+dynamicSkipped 的覆盖下限，取重写后
// 实测扫描结果（见本测试 -v 输出），防止将来扫描逻辑退化成空转；合法增删
// 模板后应同步更新该值。
const minVerifiableSQLTemplates = 321 // 2026-12-18 实测：checked=310 + dynamicSkipped=11

// dynamicExprToken 是拼接链中非字面量操作数在展平结果里的占位标记。
const dynamicExprToken = "%EXPR%"

const insertTrigger = "INSERT INTO"

// insertHeadRe 匹配 "INSERT INTO <表> (列清单) VALUES (" 的头部；表名允许
// %EXPR%（s.table(...) 拼接）与 fmt 占位符（Sprintf 格式串），列清单不含括号。
var insertHeadRe = regexp.MustCompile(`(?s)^INSERT\s+INTO\s+(.+?)\s*\(([^()]*)\)\s*VALUES\s*\(`)

// noColumnListRe 匹配无列清单简写 "INSERT INTO <表名> VALUES ("（表名为
// 单个 token，没有可与元组比对的列清单，无法静态核对）。
var noColumnListRe = regexp.MustCompile(`^INSERT\s+INTO\s+[^\s(]+\s*VALUES\s*\(`)

type sqlTemplateStats struct {
	checked         int
	dynamicSkipped  int
	noValuesSkipped int
	issues          []string
	dynamicList     []string
}

// collectSQLTemplateIssues 扫描 dir 下全部 .go 文件（含 _test.go）。
func collectSQLTemplateIssues(dir string) sqlTemplateStats {
	var stats sqlTemplateStats
	entries, err := os.ReadDir(dir)
	if err != nil {
		stats.issues = append(stats.issues, fmt.Sprintf("read package dir %s: %v", dir, err))
		return stats
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			stats.issues = append(stats.issues, fmt.Sprintf("parse %s: %v", path, err))
			continue
		}
		// 第一遍：BinaryExpr(+) 拼接链的根节点，整链展平后扫描。
		// 递归已消费的链内节点直接跳过，避免子链重复计数。
		consumedPlus := map[ast.Node]bool{}
		consumedLits := map[ast.Node]bool{}
		ast.Inspect(file, func(n ast.Node) bool {
			if be, ok := n.(*ast.BinaryExpr); ok && be.Op == token.ADD && !consumedPlus[be] {
				var sb strings.Builder
				flattenConcat(be, &sb, consumedPlus, consumedLits)
				scanFragment(fset.Position(be.Pos()), sb.String(), &stats)
			}
			return true
		})
		// 第二遍：不在任何拼接链上的独立字符串字面量（夹具切片元素、
		// 单字面量 Exec 实参等）单独扫描。
		ast.Inspect(file, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && !consumedLits[lit] {
				if s, err := strconv.Unquote(lit.Value); err == nil {
					scanFragment(fset.Position(lit.Pos()), s, &stats)
				}
			}
			return true
		})
	}
	return stats
}

// flattenConcat 递归展平 BinaryExpr(+) 拼接链：字符串 BasicLit 贡献其字面
// 内容，其余操作数（表名拼接、placeholders(n)、函数调用等）贡献 %EXPR%
// 标记 token。沿途记录已消费的链节点与链上字面量，供跳过重复扫描。
func flattenConcat(e ast.Expr, sb *strings.Builder, consumedPlus, consumedLits map[ast.Node]bool) {
	switch v := e.(type) {
	case *ast.BinaryExpr:
		if v.Op == token.ADD {
			consumedPlus[v] = true
			flattenConcat(v.X, sb, consumedPlus, consumedLits)
			flattenConcat(v.Y, sb, consumedPlus, consumedLits)
			return
		}
		sb.WriteString(dynamicExprToken)
	case *ast.ParenExpr:
		flattenConcat(v.X, sb, consumedPlus, consumedLits)
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			if s, err := strconv.Unquote(v.Value); err == nil {
				sb.WriteString(s)
				consumedLits[v] = true
				return
			}
		}
		sb.WriteString(dynamicExprToken)
	default:
		sb.WriteString(dynamicExprToken)
	}
}

// scanFragment 对一个展平片段寻找全部语句起点并核对形状。非 SQL 片段
// （无语句起点）零开销返回。
func scanFragment(pos token.Position, text string, stats *sqlTemplateStats) {
	searchFrom := 0
	for {
		idx := strings.Index(text[searchFrom:], insertTrigger)
		if idx < 0 {
			return
		}
		abs := searchFrom + idx
		seg := text[abs:]
		loc := insertHeadRe.FindStringSubmatchIndex(seg)
		if loc == nil {
			// 形态与复审描述不符的现场（按语义处理，2026-12-18）：
			//   * 无列清单简写 `INSERT INTO <表> VALUES (...)`（夹具常用，
			//     依赖表定义列序）没有可与元组比对的列清单，无法静态核对，
			//     计数跳过并记录；
			//   * failpoint 前缀 arm("INSERT INTO <表>") 与 INSERT..SELECT
			//     只有语句起点没有 VALUES 元组，同样计数跳过；
			//   * 其余含 VALUES 却解析不出 (列) VALUES 形状的视为截断模板，
			//     直接报错。
			if noColumnListRe.MatchString(seg) || !strings.Contains(seg, "VALUES") {
				stats.noValuesSkipped++
			} else {
				stats.issues = append(stats.issues, fmt.Sprintf(
					"%s: 片段含 INSERT 语句与 VALUES 但解析不出 (列) VALUES 元组形状（疑似截断模板）：%.160q",
					pos, seg))
			}
			return
		}
		end := extractTupleEnd(seg[loc[1]:])
		if end < 0 {
			stats.issues = append(stats.issues, fmt.Sprintf(
				"%s: VALUES 元组无闭合右括号（疑似截断模板）：%.160q", pos, seg))
			return
		}
		tuple := seg[loc[1] : loc[1]+end]
		colsText := seg[loc[4]:loc[5]]
		if strings.Contains(colsText, dynamicExprToken) || strings.Contains(tuple, dynamicExprToken) {
			stats.dynamicSkipped++
			stats.dynamicList = append(stats.dynamicList,
				fmt.Sprintf("%s: 元组或列清单含动态拼接（%s），无法静态核对", pos, dynamicExprToken))
		} else {
			cols := splitSQLTopLevel(colsText)
			vals := splitSQLTopLevel(tuple)
			stats.checked++
			if len(cols) != len(vals) {
				stats.issues = append(stats.issues, fmt.Sprintf(
					"%s: INSERT 模板列数(%d)与 VALUES 元素数(%d)不一致\n  列清单: %s\n  VALUES: %s",
					pos, len(cols), len(vals), colsText, tuple))
			}
		}
		searchFrom = abs + loc[1] + end + 1
	}
}

// extractTupleEnd 从 "VALUES (" 的左括号处做括号深度扫描（单引号感知，
// %EXPR% 标记与普通字符同样对待），返回相对右括号的位置；未闭合返回 -1。
// 入参从左括号之后开始，深度初值 1。
func extractTupleEnd(s string) int {
	depth := 1
	inQuote := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote {
			if c == '\'' {
				inQuote = false
			}
			continue
		}
		switch c {
		case '\'':
			inQuote = true
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// splitSQLTopLevel 按顶层逗号切分（单引号感知，字符串值内的逗号不切分），
// `?` 与字面量（如常量 1）各计一个元素。
func splitSQLTopLevel(s string) []string {
	var items []string
	depth := 0
	inQuote := false
	current := strings.Builder{}
	for _, r := range s {
		c := byte(r)
		if inQuote {
			current.WriteRune(r)
			if c == '\'' {
				inQuote = false
			}
			continue
		}
		switch c {
		case '\'':
			inQuote = true
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				items = append(items, strings.TrimSpace(current.String()))
				current.Reset()
				continue
			}
		}
		current.WriteRune(r)
	}
	if tail := strings.TrimSpace(current.String()); tail != "" {
		items = append(items, tail)
	}
	return items
}

// ---------------------------------------------------------------------------
// 灵敏度自检计数器例子（2026-12-18 第三轮复审要求的内建反例）
//
// 两个片段各自只存半截：单独不含「INSERT INTO + VALUES」双触发词，避免本
// 文件被整包扫描时把反例误报为真实回归；自检时经 fmt.Sprintf 拼回完整模板，
// 走与真实扫描相同的 scanFragment 通路断言必须 FAIL。
// ---------------------------------------------------------------------------

const (
	// sensitivityCreateRunHead 复刻 CreateRun 模板 rev49 修复后的列清单
	//（29 列）；sensitivityCreateRunTail 是修复前未同步缩短的占位符串
	//（31 个 `?`）——回归现场：列 29 / 占位符 31。
	sensitivityCreateRunHead = `INSERT INTO model_check_runs (id,system_account_id,actor_system_account_id,provider_code,target_type,target_id,target_name,target_owner_system_account_id,account_id,group_id,api_key_id,model,profile,trigger_kind,schedule_id,status,level,score,max_score,message,request_summary_json,result_summary_json,policy_snapshot_json,quality_decision_json,probe_set_version,started_at,trace_id,created_at,updated_at)`
	sensitivityCreateRunTail = ` VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`

	// sensitivityRenewHead/Tail 复刻 scheduler_lease_renew 夹具修复前形态：
	// 列清单 18 列仍含 profile，VALUES 只有 17 个元素——列 18 / 值 17。
	sensitivityRenewHead = `INSERT INTO account_quality_enforcements (account_id,system_account_id,enforcement_id,generation,state,action,recovery_model,account_config_revision,policy_revision,config_source_id,profile,penalty_threshold,recovery_interval_minutes,recovery_due_at,recovery_lease_owner,recovery_lease_until,updated_at,config_source)`
	sensitivityRenewTail = ` VALUES ('acct','sys','enf',2,'active','quality_isolate','gpt-5.6-sol',8,7,'',71,15,?,NULL,NULL,'','policy')`
)

// sensitivityFragments 拼回两个完整反例模板。必须经 fmt.Sprintf 组装而非
// `+` 拼接：`+` 链会被整包扫描当作真实模板而误报。
func sensitivityFragments() []string {
	return []string{
		fmt.Sprintf("%s%s", sensitivityCreateRunHead, sensitivityCreateRunTail),
		fmt.Sprintf("%s%s", sensitivityRenewHead, sensitivityRenewTail),
	}
}
