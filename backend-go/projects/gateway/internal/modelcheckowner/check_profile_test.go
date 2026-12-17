package modelcheckowner

import (
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// TestBusinessCheckProtocolForDriverFaces 锁定纯协议准入：同一 preset 可声明
// Chat Completions 与 Responses 两个面，账户健康检查 endpoint mode 唯一决定
// 检测协议；profile ID 只作为连接身份（认证/可信对比），不再携带任何模型
// 清单语义（无 DefaultModel/Models）。
func TestBusinessCheckProtocolForDriverFaces(t *testing.T) {
	chat, profileID, ok := businessCheckProtocolForDriver("xai", "xai_openai_v1", "chat_sse")
	if !ok || profileID != "profile_xai_openai_v1" || chat != modelcheckprotocol.ProtocolOpenAIChat {
		t.Fatalf("xai chat face = protocol=%q id=%q ok=%v", chat, profileID, ok)
	}
	responses, profileID, ok := businessCheckProtocolForDriver("xai", "xai_openai_v1", "responses_sse")
	if !ok || profileID != "profile_xai_openai_v1" || responses != modelcheckprotocol.ProtocolOpenAIResponses {
		t.Fatalf("xai responses face = protocol=%q id=%q ok=%v", responses, profileID, ok)
	}

	// GLM Responses 面：preset 声明面允许 responses_sse，协议由 mode 直接派生，
	// 不再有“目录未按协议分行回退 chat 档案”的目录分支。
	glm, _, ok := businessCheckProtocolForDriver("glm", "glm_general_openai_v1", "responses_sse")
	if !ok || glm != modelcheckprotocol.ProtocolOpenAIResponses {
		t.Fatalf("glm responses face = protocol=%q ok=%v", glm, ok)
	}
	// GLM coding Anthropic 兼容面（Kimi/GLM Coding 同构）。
	coding, codingID, ok := businessCheckProtocolForDriver("glm", "glm_coding_anthropic_v1", "messages_json")
	if !ok || coding != modelcheckprotocol.ProtocolAnthropic || codingID != "profile_glm_coding_anthropic_v1" {
		t.Fatalf("glm coding face = protocol=%q id=%q ok=%v", coding, codingID, ok)
	}
	// Kimi Anthropic 兼容面（owner 侧必测准入）。
	kimi, kimiID, ok := businessCheckProtocolForDriver("moonshot", "moonshot_anthropic_v1", "messages_sse")
	if !ok || kimi != modelcheckprotocol.ProtocolAnthropic || kimiID != "profile_moonshot_anthropic_v1" {
		t.Fatalf("moonshot face = protocol=%q id=%q ok=%v", kimi, kimiID, ok)
	}
	// generic Gemini 原生面（registry 允许面开放）。
	genericGemini, genericGeminiID, ok := businessCheckProtocolForDriver("generic", "generic_gemini_v1beta", "generate_content_json")
	if !ok || genericGemini != modelcheckprotocol.ProtocolGeminiNative || genericGeminiID != "profile_generic_gemini_v1beta" {
		t.Fatalf("generic gemini face = protocol=%q id=%q ok=%v", genericGemini, genericGeminiID, ok)
	}
}

// TestBusinessCheckProtocolRejectsNonStandardModes 锁定 8 模式之外的形态一律
// 拒绝：媒体/工具/附属能力模式、跨协议模式与未知 preset 全部 fail closed。
func TestBusinessCheckProtocolRejectsNonStandardModes(t *testing.T) {
	for _, mode := range []string{"images_json", "video_create", "audio_speech", "interactions_json", "count_tokens", "message_token_counting", "embed_content", "", " chat_sse "} {
		if _, _, ok := businessCheckProtocolForDriver("xai", "xai_openai_v1", mode); ok {
			t.Fatalf("non-standard mode %q must be rejected", mode)
		}
	}
	// 跨协议：Gemini 原生 preset 不允许 OpenAI chat 形态（mode 本身是 8 标准
	// 模式之一，但 preset 词表不允许）。
	if _, _, ok := businessCheckProtocolForDriver("gemini", "gemini_native_v1beta", "chat_sse"); ok {
		t.Fatal("gemini native preset must reject chat_sse")
	}
	// 收窄词表：deepseek Anthropic preset 只允许 messages 面。
	if _, _, ok := businessCheckProtocolForDriver("deepseek", "deepseek_anthropic_v1", "chat_json"); ok {
		t.Fatal("deepseek anthropic preset must reject chat_json")
	}
	if _, _, ok := businessCheckProtocolForDriver("anthropic", "anthropic_v1", "messages_json"); !ok {
		t.Fatal("anthropic preset must allow messages_json")
	}
	if _, _, ok := businessCheckProtocolForDriver("xai", "unknown_preset", "chat_sse"); ok {
		t.Fatal("unknown preset must fail closed")
	}
}

// TestBusinessCheckProtocolForDriverRequiresCombo 锁定连接组合校验：driver 与
// preset 不构成 registry 允许组合时 fail closed；driver 为空的
// businessCheckProtocol 只校验 preset/mode（组合由调用方校验）。
func TestBusinessCheckProtocolForDriverRequiresCombo(t *testing.T) {
	if _, _, ok := businessCheckProtocolForDriver("gemini", "xai_openai_v1", "chat_sse"); ok {
		t.Fatal("driver/preset mismatch must fail closed")
	}
	if protocol, profileID, ok := businessCheckProtocol("xai_openai_v1", "chat_json"); !ok || protocol != modelcheckprotocol.ProtocolOpenAIChat || profileID != "profile_xai_openai_v1" {
		t.Fatalf("businessCheckProtocol without driver = %q %q %v", protocol, profileID, ok)
	}
}

// TestBusinessCheckProfileID 锁定 preset→profile ID 唯一映射辅助：已知 preset
// 返回完整 profile ID；未知/空白 preset fail closed。
func TestBusinessCheckProfileID(t *testing.T) {
	if profileID, ok := businessCheckProfileID(" moonshot_anthropic_v1 "); !ok || profileID != "profile_moonshot_anthropic_v1" {
		t.Fatalf("businessCheckProfileID = %q %v", profileID, ok)
	}
	if _, ok := businessCheckProfileID("unknown_preset"); ok {
		t.Fatal("unknown preset must fail closed")
	}
	if _, ok := businessCheckProfileID(""); ok {
		t.Fatal("empty preset must fail closed")
	}
}

// TestBusinessCheckEndpointModeCombosOnlyStandardText 锁定 SQL 谓词数据源：
// registry 组合过滤后只含 8 个标准文本模式，且每条组合的 mode 都能解析出协议。
func TestBusinessCheckEndpointModeCombosOnlyStandardText(t *testing.T) {
	combos := businessCheckEndpointModeCombos()
	if len(combos) == 0 {
		t.Fatal("registry must expose standard-text endpoint mode combos")
	}
	for _, combo := range combos {
		if _, ok := modelcheckprotocol.ProtocolForEndpointMode(combo.Mode); !ok {
			t.Fatalf("combo mode %q is not a standard text mode", combo.Mode)
		}
		if combo.Domain != "chat" {
			t.Fatalf("combo domain must be chat, got %q", combo.Domain)
		}
	}
	seen := make(map[string]bool, len(combos))
	for _, combo := range combos {
		key := combo.Driver + "\x00" + combo.Preset + "\x00" + combo.Mode
		if seen[key] {
			t.Fatalf("duplicate combo %q", key)
		}
		seen[key] = true
	}
}

// TestModelCheckEndpointModePredicateShape 锁定候选 SQL 谓词形状：由 registry
// 组合生成参数无关的 (driver,preset,mode IN ...) 子句，媒体模式不出现。
func TestModelCheckEndpointModePredicateShape(t *testing.T) {
	predicate := modelCheckEndpointModePredicate("a.connection_driver_code", "hc.connection_preset_code", "a.health_check_endpoint_mode")
	if predicate == "" || predicate == "FALSE" {
		t.Fatalf("predicate must be generated from registry combos: %q", predicate)
	}
	// 每个 (driver,preset,mode IN ...) 子句必须自闭合；缺右括号会把整条
	// 候选查询变成 SQL 语法错误（PG 实跑发现）。括号数量平衡还不够：必须
	// 保留最外层包裹，否则 OR 会泄漏到调用方的 AND 上下文、绕过租户谓词。
	if strings.Count(predicate, "(") != strings.Count(predicate, ")") {
		t.Fatalf("predicate parentheses must balance: %s", predicate)
	}
	trimmed := strings.TrimSpace(predicate)
	if !strings.HasPrefix(trimmed, "(") || !strings.HasSuffix(trimmed, ")") {
		t.Fatalf("predicate must be wrapped in one outer group: %s", predicate)
	}
	clauses := strings.Split(strings.TrimSuffix(strings.TrimPrefix(trimmed, "("), ")"), " OR ")
	if len(clauses) == 0 {
		t.Fatalf("predicate must contain at least one OR clause: %s", predicate)
	}
	for _, clause := range clauses {
		if !strings.HasPrefix(clause, "(") || !strings.HasSuffix(clause, ")") || strings.Count(clause, "(") != strings.Count(clause, ")") {
			t.Fatalf("each OR clause must be self-contained and parenthesized: %q in %s", clause, predicate)
		}
		if !strings.Contains(clause, " IN (") {
			t.Fatalf("each OR clause must carry its own mode IN list: %q", clause)
		}
	}
	for _, banned := range []string{"images_json", "interactions_json", "count_tokens", "video_", "audio_", "message_token_counting"} {
		if strings.Contains(predicate, banned) {
			t.Fatalf("predicate must not contain non-standard mode %q: %s", banned, predicate)
		}
	}
	for _, want := range []string{"chat_json", "chat_sse", "responses_json", "responses_sse", "messages_json", "messages_sse", "generate_content_json", "generate_content_sse"} {
		if !strings.Contains(predicate, "'"+want+"'") {
			t.Fatalf("predicate must allow %q: %s", want, predicate)
		}
	}
}
