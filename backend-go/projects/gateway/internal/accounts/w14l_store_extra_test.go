package accounts

// w14l 覆盖率收尾（三）：reserveAndEnqueueAccountHealthSnapshot 版本臂、
// groupOwnerAndProvider 空属主臂、测试会话跨域/缺失臂与取消原因传播臂。

import (
	"strings"
	"testing"
)

func TestW14LMiscPureArms(t *testing.T) {
	// 单字符掩码臂。
	if got := MaskSecret("x"); got != "x***" {
		t.Fatalf("单字符掩码不符：%q", got)
	}
	// 内置适配器携带 custom 配置 → 拒绝臂。
	if _, err := NormalizeAccountBalanceConfig(map[string]any{
		"adapter": "builtin", "custom": map[string]any{},
	}); err == nil {
		t.Fatal("内置查询不应接受 custom 配置")
	}
}

func TestW14LMiscPureArms2(t *testing.T) {
	// 额度恢复策略：超长策略拒绝臂（两个账户类型都带超长时区文本撑大编码长度）。
	huge := strings.Repeat("w", quotaRecoveryMaxPolicyBytes)
	if _, err := normalizeQuotaRecoveryPolicy(map[string]any{
		"api_key":      map[string]any{"timezone": huge},
		"google_oauth": map[string]any{"timezone": huge},
	}); err == nil {
		t.Fatal("超长策略应拒绝")
	}
	// 客户端兼容：codex 响应默认值与非法值（gpt + openai/v1 才走严格校验）。
	profile := protocolProfileRef{ProviderCode: "gpt", ProtocolCode: "openai", ProtocolVersion: "v1"}
	compat, err := normalizeOpenAIAccountClientCompatibility("gpt", "", profile)
	if err != nil || compat != "codex_responses" {
		t.Fatalf("历史空面应按旧口径落 codex_responses：%q %v", compat, err)
	}
	if _, err := normalizeOpenAIAccountClientCompatibility("gpt", "bogus-compat", profile); err == nil {
		t.Fatal("非法兼容值应拒绝")
	}
	// 2026-12-01 协议单选（C279）：同一 openai/v1 档案按 protocolFace 收窄。
	chatProfile := profile
	chatProfile.ProtocolFace = "chat_completions"
	if got := deriveOpenAIAccountClientCompatibility("gpt", chatProfile); got != "openai_standard" {
		t.Fatalf("gpt Chat Completions 不应派生 codex_responses：%q", got)
	}
	if got, err := normalizeOpenAIAccountClientCompatibility("gpt", "codex_responses", chatProfile); err != nil || got != "openai_standard" {
		t.Fatalf("gpt Chat Completions 存量 codex 值应收敛 openai_standard：%q %v", got, err)
	}
	responsesProfile := profile
	responsesProfile.ProtocolFace = "responses"
	if got := deriveOpenAIAccountClientCompatibility("gpt", responsesProfile); got != "codex_responses" {
		t.Fatalf("gpt Responses 应派生 codex_responses：%q", got)
	}
	imageProfile := profile
	imageProfile.ProtocolFace = "image"
	if got := deriveOpenAIAccountClientCompatibility("gpt", imageProfile); got != "openai_standard" {
		t.Fatalf("gpt 图像域账户不应派生 codex_responses：%q", got)
	}
	// 数字判定臂。
	if !isAllDigits("204") || isAllDigits("") || isAllDigits("20a") {
		t.Fatal("isAllDigits 判定不符")
	}
}
