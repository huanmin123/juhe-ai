package modelcheckowner

import (
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// TestBusinessCheckStreamingProtocolForDriverFaces 锁定双形态准入的纯协议
// 解析（设计 §4.1 条件①②）：同一 preset 可声明 Chat Completions 与 Responses
// 两个面，账户健康检查 endpoint mode 唯一决定检测协议；辅助探针执行形态恒为
// 该协议的流式变体，题库两跳形态为同协议派生非流式 JSON 变体，preset 词表
// 必须同时允许这两种形态。profile ID 只作为连接身份（认证策略入参），不再
// 携带任何模型清单语义。
func TestBusinessCheckStreamingProtocolForDriverFaces(t *testing.T) {
	cases := []struct {
		driver        string
		preset        string
		accountMode   string
		protocol      modelcheckprotocol.Protocol
		profileID     string
		streamingMode string
	}{
		{"xai", "xai_openai_v1", "chat_sse", modelcheckprotocol.ProtocolOpenAIChat, "profile_xai_openai_v1", "chat_sse"},
		{"xai", "xai_openai_v1", "chat_json", modelcheckprotocol.ProtocolOpenAIChat, "profile_xai_openai_v1", "chat_sse"},
		{"xai", "xai_openai_v1", "responses_sse", modelcheckprotocol.ProtocolOpenAIResponses, "profile_xai_openai_v1", "responses_sse"},
		{"xai", "xai_openai_v1", "responses_json", modelcheckprotocol.ProtocolOpenAIResponses, "profile_xai_openai_v1", "responses_sse"},
		// GLM Responses 面：preset 声明面允许派生流式形态，协议由账户形态直接
		// 派生，不再有"目录未按协议分行回退 chat 档案"的目录分支。
		{"glm", "glm_general_openai_v1", "responses_json", modelcheckprotocol.ProtocolOpenAIResponses, "profile_glm_general_openai_v1", "responses_sse"},
		// GLM coding Anthropic 兼容面（Kimi/GLM Coding 同构）。
		{"glm", "glm_coding_anthropic_v1", "messages_json", modelcheckprotocol.ProtocolAnthropic, "profile_glm_coding_anthropic_v1", "messages_sse"},
		// Kimi Anthropic 兼容面（owner 侧必测准入）。
		{"moonshot", "moonshot_anthropic_v1", "messages_sse", modelcheckprotocol.ProtocolAnthropic, "profile_moonshot_anthropic_v1", "messages_sse"},
		// generic Gemini 原生面（registry 允许面开放）。
		{"generic", "generic_gemini_v1beta", "generate_content_json", modelcheckprotocol.ProtocolGeminiNative, "profile_generic_gemini_v1beta", "generate_content_sse"},
	}
	for _, tc := range cases {
		protocol, profileID, streamingMode, ok := businessCheckStreamingProtocolForDriver(tc.driver, tc.preset, tc.accountMode)
		if !ok || protocol != tc.protocol || profileID != tc.profileID || streamingMode != tc.streamingMode {
			t.Fatalf("%s/%s %s = protocol=%q id=%q streaming=%q ok=%v, want %q %q %q", tc.driver, tc.preset, tc.accountMode, protocol, profileID, streamingMode, ok, tc.protocol, tc.profileID, tc.streamingMode)
		}
		if !modelcheckprotocol.EndpointModeIsStreaming(streamingMode) {
			t.Fatalf("execution mode %q must be streaming", streamingMode)
		}
		jsonMode := modelcheckprotocol.EndpointModeForProtocol(tc.protocol, false)
		if jsonMode == "" || !presetAllowsEndpointMode(tc.preset, jsonMode) {
			t.Fatalf("%s/%s %s: preset must also allow derived JSON mode %q", tc.driver, tc.preset, tc.accountMode, jsonMode)
		}
	}
}

// TestBusinessCheckStreamingProtocolRejectsNonStandardModes 锁定 8 模式之外的
// 形态一律拒绝：媒体/工具/附属能力模式、跨协议模式、未知 preset 与带空白的
// 脏列值全部 fail closed（ProtocolForEndpointMode 内部 trim，字面锁定在
// streaming 变体执行，不静默修整后放行）。
func TestBusinessCheckStreamingProtocolRejectsNonStandardModes(t *testing.T) {
	for _, mode := range []string{"images_json", "video_create", "audio_speech", "interactions_json", "count_tokens", "message_token_counting", "embed_content", "", " chat_sse ", "chat_sse "} {
		if _, _, _, ok := businessCheckStreamingProtocolForDriver("xai", "xai_openai_v1", mode); ok {
			t.Fatalf("non-standard mode %q must be rejected", mode)
		}
	}
	// 跨协议：Gemini 原生 preset 不允许 OpenAI chat 形态（账户形态本身是 8
	// 标准模式之一，但派生流式形态不在 preset 词表内）。
	if _, _, _, ok := businessCheckStreamingProtocolForDriver("gemini", "gemini_native_v1beta", "chat_sse"); ok {
		t.Fatal("gemini native preset must reject chat_sse")
	}
	// 收窄词表：deepseek Anthropic preset 只允许 messages 面。
	if _, _, _, ok := businessCheckStreamingProtocolForDriver("deepseek", "deepseek_anthropic_v1", "chat_json"); ok {
		t.Fatal("deepseek anthropic preset must reject chat_json")
	}
	if _, _, _, ok := businessCheckStreamingProtocolForDriver("anthropic", "anthropic_v1", "messages_json"); !ok {
		t.Fatal("anthropic preset must allow messages_json (streaming execution)")
	}
	if _, _, _, ok := businessCheckStreamingProtocolForDriver("xai", "unknown_preset", "chat_sse"); ok {
		t.Fatal("unknown preset must fail closed")
	}
}

// TestBusinessCheckStreamingProtocolForDriverRequiresCombo 锁定连接组合校验：
// driver 与 preset 不构成 registry 允许组合时 fail closed；driver 为空时
// 跳过组合校验（由调用方另行校验 connection_driver_code）。
func TestBusinessCheckStreamingProtocolForDriverRequiresCombo(t *testing.T) {
	if _, _, _, ok := businessCheckStreamingProtocolForDriver("gemini", "xai_openai_v1", "chat_sse"); ok {
		t.Fatal("driver/preset mismatch must fail closed")
	}
	if _, _, _, ok := businessCheckStreamingProtocolForDriver("xai", "gemini_native_v1beta", "responses_json"); ok {
		t.Fatal("driver/preset mismatch must fail closed")
	}
	if protocol, profileID, streamingMode, ok := businessCheckStreamingProtocolForDriver("", "xai_openai_v1", "chat_json"); !ok || protocol != modelcheckprotocol.ProtocolOpenAIChat || profileID != "profile_xai_openai_v1" || streamingMode != "chat_sse" {
		t.Fatalf("businessCheckStreamingProtocolForDriver without driver = %q %q %q %v", protocol, profileID, streamingMode, ok)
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
