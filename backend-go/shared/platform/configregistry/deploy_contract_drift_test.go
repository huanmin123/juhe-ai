package configregistry

// deploy_contract_drift_test.go 补漂移测试的部署契约方向（T354，升级兼容与
// 迁移账本设计 §12.4）：部署侧契约文件（docker/single-server/.env.example
// 与 README 的「.env 契约」段）里声明的 JUHE_AI_* 变量必须已在注册表或
// DeployOnly 登记——以后再出现「文档有、注册表没有」时测试失败。
//
// 收割边界说明（T354 取证结论）：漂移收割只看 Go 源里的完整字符串字面量，
// 已删除变量的残留行（生产 /opt/juhe-ai/.env、本地 .env 镜像）不在任何
// 收割范围，它们由启动 WARN 与 check-config 按「未登记残留」列出——这是
// 设计行为，不得为消除 WARN 把已删除变量补登记（登记会让残留静默放行）。
// 因此本文件只锁定「现行契约」两个机器可解析的锚：
//   - .env.example：逐行 KEY=VALUE，键全集参与比对；
//   - README「.env 契约」段：取条目列表的行首反引号名（契约变量都以
//     `- \`JUHE_AI_*\` 名开头成条）；段内「[已退役 …]」标注与 2026-10-14
//     起三个「需从 .env 删除的行」退役小节不参与（里面列的就是未登记的
//     已删除变量）。仅在别的条目行内被提及的名字（如 TRUST_PROXY 只跟在
//     COOKIE_SECURE 条目内）由 .env.example 方向兜底。

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestSingleServerEnvTemplateInRegistry 锁定 .env.example 的每个 JUHE_AI_*
// 键都已登记（注册表或 DeployOnly）。
func TestSingleServerEnvTemplateInRegistry(t *testing.T) {
	root := repoRoot(t)
	content, err := os.ReadFile(filepath.Join(root, "docker", "single-server", ".env.example"))
	if err != nil {
		t.Fatalf("读取部署 env 模板: %v", err)
	}
	keys := envTemplateKeys(string(content))
	if len(keys) == 0 {
		t.Fatal("env 模板解析出 0 个 JUHE_AI_* 键，解析器失效")
	}
	unknown := unknownAgainstRegistry(keys)
	if len(unknown) > 0 {
		t.Fatalf("部署 env 模板存在未登记的 JUHE_AI_* 键 %d 个: %v——请在 entries_gen.go / deploy_only.go 补登记后再上模板", len(unknown), unknown)
	}
}

// TestSingleServerReadmeContractInRegistry 锁定 README「.env 契约」段的
// 条目名都已登记（注册表或 DeployOnly）。
func TestSingleServerReadmeContractInRegistry(t *testing.T) {
	root := repoRoot(t)
	content, err := os.ReadFile(filepath.Join(root, "docker", "single-server", "README.md"))
	if err != nil {
		t.Fatalf("读取部署 README: %v", err)
	}
	names, err := readmeContractNames(string(content))
	if err != nil {
		t.Fatalf("README 契约段解析失败: %v", err)
	}
	if len(names) < 10 {
		t.Fatalf("README 契约段解析出 %d 个条目名，解析器疑似失效（锚标题变更？）", len(names))
	}
	unknown := unknownAgainstRegistry(names)
	if len(unknown) > 0 {
		t.Fatalf("README .env 契约段存在未登记的 JUHE_AI_* 条目 %d 个: %v——请在 entries_gen.go / deploy_only.go 补登记，或按退役口径移入「需从 .env 删除的行」小节", len(unknown), unknown)
	}
}

// ---- 解析器（对真实部署文件的结构约定见文件头注释） ----

var (
	envKeyPattern      = regexp.MustCompile(`^(export +)?([A-Z0-9_]+)=`)
	readmeLeadPattern  = regexp.MustCompile("^- +`([A-Z0-9_]+)")
	contractHeadPrefix = "## .env 契约"
	retiredHeadPrefix  = "### 部署时需同步从 .env 移除的行"
)

// envTemplateKeys 提取 env 文件文本里的 JUHE_AI_* 键（注释行跳过，export
// 前缀剥离；与 check-config --env-file 的行形态约定一致）。
func envTemplateKeys(content string) []string {
	seen := map[string]struct{}{}
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		match := envKeyPattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		key := match[2]
		if strings.HasPrefix(key, "JUHE_AI_") {
			seen[key] = struct{}{}
		}
	}
	return sortedStringSet(seen)
}

// readmeContractNames 从部署 README 提取「.env 契约」段的条目名：从
// contractHeadPrefix 标题行到第一个退役小节（retiredHeadPrefix）之间的
// `- ` 列表行，取行首反引号内的变量名（只收 JUHE_AI_*）。
func readmeContractNames(content string) ([]string, error) {
	lines := strings.Split(content, "\n")
	inContract := false
	seen := map[string]struct{}{}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			inContract = strings.HasPrefix(trimmed, contractHeadPrefix)
			continue
		}
		if !inContract {
			continue
		}
		if strings.HasPrefix(trimmed, retiredHeadPrefix) {
			break
		}
		if match := readmeLeadPattern.FindStringSubmatch(trimmed); match != nil {
			if name := match[1]; strings.HasPrefix(name, "JUHE_AI_") {
				seen[name] = struct{}{}
			}
		}
	}
	if len(seen) == 0 {
		return nil, os.ErrNotExist
	}
	return sortedStringSet(seen), nil
}

// unknownAgainstRegistry 返回名单里既未登记也不是 DeployOnly 的变量（排序稳定）。
func unknownAgainstRegistry(names []string) []string {
	unknown := []string{}
	for _, name := range names {
		if !Known(name) && !DeployOnly(name) {
			unknown = append(unknown, name)
		}
	}
	return unknown
}

func sortedStringSet(set map[string]struct{}) []string {
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sortStrings(names)
	return names
}

// ---- 解析器夹具单测（不依赖仓库文件内容） ----

func TestEnvTemplateKeys(t *testing.T) {
	content := "# 注释 JUHE_AI_COMMENT_ONLY=\n" +
		"JUHE_AI_SECRET=abc\n" +
		"export JUHE_AI_REDIS_URL=redis://x\n" +
		"POSTGRES_PASSWORD=plain\n" +
		"JUHE_AI_SECRET=dup\n"
	keys := envTemplateKeys(content)
	if len(keys) != 2 || keys[0] != "JUHE_AI_REDIS_URL" || keys[1] != "JUHE_AI_SECRET" {
		t.Fatalf("env 模板键解析错误: %v", keys)
	}
}

func TestReadmeContractNamesSkipsRetiredSection(t *testing.T) {
	content := strings.Join([]string{
		"# 部署 README",
		"## .env 契约（模板见同目录 `.env.example`）",
		"- `JUHE_AI_SECRET`：强随机。",
		"- `JUHE_AI_COOKIE_SECURE=true`（HTTPS 已启用）；`JUHE_AI_TRUST_PROXY=true`（经 Caddy）。",
		"- **[已退役 2026-10-31]** `JUHE_AI_CHAT_MAX_CONVERSATIONS_PER_USER`：随 AI 问答退役。",
		"- 行内提及 `JUHE_AI_REDIS_STATE_URL` 已删除，不是条目。",
		"### 部署时需同步从 .env 移除的行（2026-10-14）",
		"- `JUHE_AI_REDIS_CACHE_URL`：退役清单里的名字不参与比对。",
		"",
	}, "\n")
	names, err := readmeContractNames(content)
	if err != nil {
		t.Fatal(err)
	}
	// COOKIE_SECURE 条目带 `=true` 值尾巴，仍按名提取；TRUST_PROXY 只在同行
	// 其他子句出现，不算条目；退役标注行、行内提及与退役小节都不计入。
	if len(names) != 2 || names[0] != "JUHE_AI_COOKIE_SECURE" || names[1] != "JUHE_AI_SECRET" {
		t.Fatalf("README 契约名解析错误: %v（退役标注行、行内提及与退役小节都不得计入）", names)
	}
}

func TestReadmeContractNamesMissingHeading(t *testing.T) {
	if _, err := readmeContractNames("# 无契约段\n"); err == nil {
		t.Fatal("缺「.env 契约」标题时应报错而不是静默返回空")
	}
}
