package configregistry

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// 漂移测试（升级兼容与迁移账本设计 §12.4）：重新收割全仓非测试 Go 源中的
// JUHE_AI_* 字符串字面量，与注册表双向比对——
// 代码有而注册表缺 → 失败；注册表有而代码无 → 失败（条目已删但登记残留）。
// 收割走 Go AST（只看 token.STRING 字面量），注释中的历史变量名不参与比对，
// 避免"注释字面量自收割"把已删除 env 续命。动态拼接的 env 名不在收割范围
// （已知边界，登记后可手工补 Entry 并在收割排除清单登记）。
func TestHarvestedNamesMatchRegistry(t *testing.T) {
	root := repoRoot(t)
	harvested := map[string][]string{} // name -> projects
	for _, project := range []string{"gateway", "jobs", "maintenance"} {
		base := filepath.Join(root, "backend-go", "projects", project)
		filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if d.Name() == "node_modules" || d.Name() == ".git" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			if isRegistrySourceFile(path) {
				return nil
			}
			harvestFile(t, path, project, harvested)
			return nil
		})
	}
	filepath.WalkDir(filepath.Join(root, "backend-go", "shared"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if isRegistrySourceFile(path) {
			return nil
		}
		harvestFile(t, path, "", harvested) // shared 归属全部三进程
		return nil
	})

	missing := []string{}
	for _, name := range sortedKeys(harvested) {
		// deploy_only.go 自身会携带这些字面量；它们不登记为应用配置。
		if !Known(name) && !DeployOnly(name) {
			missing = append(missing, name)
		}
	}
	stale := staleRegistryNames(harvested, Names())
	if len(missing) > 0 {
		t.Fatalf("代码中存在但注册表缺失的 env 字面量 %d 个: %v——请在 entries_gen.go 补登记（重新收割）", len(missing), missing)
	}
	if len(stale) > 0 {
		t.Fatalf("注册表存在但代码已无字面量的残留条目 %d 个: %v——请重新收割 entries_gen.go", len(stale), stale)
	}
}

// entries_gen.go 是注册表自身的数据文件；把它排除在收割之外，stale 方向才
// 能真正校验“注册表有、代码无”。同目录的 deploy_only.go 仍需参与比对。
func isRegistrySourceFile(path string) bool {
	return strings.HasSuffix(filepath.ToSlash(path), "/configregistry/entries_gen.go")
}

func staleRegistryNames(harvested map[string][]string, names []string) []string {
	stale := []string{}
	for _, name := range names {
		if _, present := harvested[name]; !present {
			stale = append(stale, name)
		}
	}
	return stale
}

func TestRegistrySourceFileExcluded(t *testing.T) {
	cases := map[string]bool{
		filepath.Join("backend-go", "shared", "platform", "configregistry", "entries_gen.go"): true,
		filepath.Join("backend-go", "shared", "platform", "configregistry", "deploy_only.go"): false,
		filepath.Join("backend-go", "projects", "gateway", "entries_gen.go"):                  false,
	}
	for path, want := range cases {
		if got := isRegistrySourceFile(path); got != want {
			t.Errorf("isRegistrySourceFile(%q)=%v, want %v", path, got, want)
		}
	}
}

func TestStaleRegistryNames(t *testing.T) {
	harvested := map[string][]string{"JUHE_AI_PRESENT": []string{"gateway"}}
	stale := staleRegistryNames(harvested, []string{"JUHE_AI_PRESENT", "JUHE_AI_MISSING"})
	if len(stale) != 1 || stale[0] != "JUHE_AI_MISSING" {
		t.Fatalf("stale 方向应命中注册表有、代码无的条目，实际 %v", stale)
	}
}

// 注释中的历史变量名不参与收割，只有字符串字面量登记（T9）。
// 注释里刻意带上引号，确保旧的全文本正则方案会误收割、AST 方案不会。
func TestHarvestFileIgnoresComments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sample.go")
	content := "package sample\n\n// \"JUHE_AI_COMMENT_ONLY\" 已删除的旧变量\nvar _ = \"JUHE_AI_CODE_LITERAL\"\nvar _ = `JUHE_AI_RAW_LITERAL`\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写临时文件: %v", err)
	}
	harvested := map[string][]string{}
	harvestFile(t, path, "gateway", harvested)
	if _, ok := harvested["JUHE_AI_COMMENT_ONLY"]; ok {
		t.Fatal("注释中的变量名不应被收割")
	}
	for _, name := range []string{"JUHE_AI_CODE_LITERAL", "JUHE_AI_RAW_LITERAL"} {
		if _, ok := harvested[name]; !ok {
			t.Fatalf("字符串字面量 %s 应被收割", name)
		}
	}
}

func harvestFile(t *testing.T, path, project string, harvested map[string][]string) {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("解析 %s: %v", path, err)
	}
	ast.Inspect(parsed, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		name, err := strconv.Unquote(literal.Value)
		if err != nil || !envNamePattern.MatchString(name) {
			return true
		}
		if project == "" {
			// shared 层：三进程通用，已由 entries_gen 归属；只参与集合比对。
			harvested[name] = append(harvested[name], "shared")
		} else {
			harvested[name] = append(harvested[name], project)
		}
		return true
	})
}

var envNamePattern = regexp.MustCompile(`^JUHE_AI_[A-Z0-9_]+$`)

func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// repoRoot 从包目录向上找 .git（工作目录 = 本包目录）。
func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	dir := filepath.Dir(thisFile)
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatal("未找到仓库根（.git）")
	return ""
}
