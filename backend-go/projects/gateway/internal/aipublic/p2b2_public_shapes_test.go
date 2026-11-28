package aipublic

// P2b2（自定义模型与模型映射设计 §11.5）公开面离线形状回归：读取侧
// supportedModels 仅 exact 字符串 + supportedPatterns（prefix 带星原名）拆分、
// 写侧 supportedPatterns 解析（带星原名原样落 prefix 项）与合并载体。
// PG 端到端形状（创建/更新省略语义、重派生、409）走既有受外部库门的用例族。

import (
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// TestP2B2SanitizeAccountItemExactPatternSplit 钉住读取侧拆分：exact 项进
// supportedModels（裸名字符串），prefix 项进 supportedPatterns（带星原名，
// 支持项 upstream_model 原样输出）；两集合各自为空时字段省略。
func TestP2B2SanitizeAccountItemExactPatternSplit(t *testing.T) {
	item := sanitizeAccountItem(&accounts.ListItem{
		ID: "a1", Name: "acc", ProviderCode: "gpt", Type: "api_key", Status: "active",
	}, []accountscore.SupportedModelInput{
		{Model: "gpt-4o-mini", MatchMode: accountscore.SupportMatchModeExact},
		{Model: "gpt-4*", MatchMode: accountscore.SupportMatchModePrefix},
		{Model: "gpt-4.1", MatchMode: accountscore.SupportMatchModeExact},
	})
	if want := []string{"gpt-4o-mini", "gpt-4.1"}; len(item.SupportedModels) != len(want) ||
		item.SupportedModels[0] != want[0] || item.SupportedModels[1] != want[1] {
		t.Fatalf("supportedModels 应仅 exact 裸名：%v", item.SupportedModels)
	}
	if len(item.SupportedPatterns) != 1 || item.SupportedPatterns[0] != "gpt-4*" {
		t.Fatalf("supportedPatterns 应为带星原名且不得重复补星：%v", item.SupportedPatterns)
	}

	onlyExact := sanitizeAccountItem(&accounts.ListItem{ID: "a2", Type: "api_key"},
		[]accountscore.SupportedModelInput{{Model: "m1", MatchMode: accountscore.SupportMatchModeExact}})
	if onlyExact.SupportedPatterns != nil {
		t.Fatalf("无 prefix 项应省略 supportedPatterns：%v", onlyExact.SupportedPatterns)
	}
	onlyPrefix := sanitizeAccountItem(&accounts.ListItem{ID: "a3", Type: "api_key"},
		[]accountscore.SupportedModelInput{{Model: "m2*", MatchMode: accountscore.SupportMatchModePrefix}})
	if onlyPrefix.SupportedModels != nil || len(onlyPrefix.SupportedPatterns) != 1 ||
		onlyPrefix.SupportedPatterns[0] != "m2*" {
		t.Fatalf("无 exact 项应省略 supportedModels 且 prefix 原样输出：%v / %v", onlyPrefix.SupportedModels, onlyPrefix.SupportedPatterns)
	}
}

// TestP2B2ParsePublicSupportPatterns 钉住写侧 patterns 解析：字符串数组、
// 2..200 字符（末尾 * 前至少 1 个字符）、单个末尾星号必需，带星原名原样返回。
func TestP2B2ParsePublicSupportPatterns(t *testing.T) {
	values, message := parsePublicSupportPatterns([]any{"gpt-4-*", "vl-*"})
	if message != "" || len(values) != 2 || values[0] != "gpt-4-*" || values[1] != "vl-*" {
		t.Fatalf("合法 patterns 应带星原名解析（不去星）：%v %q", values, message)
	}

	if _, message = parsePublicSupportPatterns("gpt-*"); !strings.Contains(message, "array") {
		t.Fatalf("非数组应拒绝：%q", message)
	}
	if _, message = parsePublicSupportPatterns([]any{"gpt-4"}); !strings.Contains(message, "末尾星号") {
		t.Fatalf("缺星应拒绝：%q", message)
	}
	if _, message = parsePublicSupportPatterns([]any{"*"}); !strings.Contains(message, "末尾星号") {
		t.Fatalf("裸星（长度 1）应拒绝：%q", message)
	}
	if _, message = parsePublicSupportPatterns([]any{42}); !strings.Contains(message, "string") {
		t.Fatalf("非字符串条目应拒绝：%q", message)
	}
	long := strings.Repeat("x", 199) + "*" // 含星总长 200 = 上界
	if values, message = parsePublicSupportPatterns([]any{long}); message != "" || len(values) != 1 {
		t.Fatalf("含星 200 字符应通过：%v %q", values, message)
	}
	tooLong := strings.Repeat("x", 200) + "*" // 含星 201 > 上界
	if _, message = parsePublicSupportPatterns([]any{tooLong}); !strings.Contains(message, "末尾星号") {
		t.Fatalf("超长应拒绝：%q", message)
	}
}

// TestP2B2PublicSupportModelItemsFromBodies 钉住合并载体：models 逐项 exact、
// patterns 按带星原名落 prefix、空白条目跳过（裸星与重复由写面
// buildSupportModelSet 与语法终审拒绝，本函数不做猜测性过滤）。
func TestP2B2PublicSupportModelItemsFromBodies(t *testing.T) {
	items := publicSupportModelItemsFromBodies([]string{"m1", "  ", "m2"}, []string{"p1-*", ""})
	if len(items) != 3 {
		t.Fatalf("空白应跳过：%+v", items)
	}
	if items[0].Model != "m1" || items[0].MatchMode != accountscore.SupportMatchModeExact ||
		items[1].Model != "m2" || items[1].MatchMode != accountscore.SupportMatchModeExact {
		t.Fatalf("models 应逐项 exact：%+v", items)
	}
	if items[2].Model != "p1-*" || items[2].MatchMode != accountscore.SupportMatchModePrefix {
		t.Fatalf("patterns 应保留带星原名落 prefix（p1-* → p1-*）：%+v", items[2])
	}
}
