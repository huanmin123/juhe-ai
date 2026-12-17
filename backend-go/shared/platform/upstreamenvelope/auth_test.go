package upstreamenvelope

// AuthNone 显式无认证策略契约（W2 F3 接线裁决 2026-10-12）：仅供已解析为
// 无凭据请求的调用方显式选择，Apply 不写任何头；不是缺省/兜底——零值策略
// 与其余策略的空 token 仍显式失败，不静默发出无认证请求。

import (
	"net/http"
	"strings"
	"testing"
)

func TestAuthNoneAppliesNoHeader(t *testing.T) {
	header := http.Header{}
	if err := (Auth{Strategy: AuthNone}).Apply(header); err != nil {
		t.Fatalf("AuthNone Apply err=%v", err)
	}
	if len(header) != 0 {
		t.Fatalf("AuthNone 不得写任何头: %v", header)
	}
	// 附加头映射同样不应用：AuthNone 的契约是本策略整体沉默，不与
	// ExtraHeaders 组合出半认证形态。
	header = http.Header{}
	if err := (Auth{Strategy: AuthNone, ExtraHeaders: map[string]string{"X-Trace": "w2"}}).Apply(header); err != nil {
		t.Fatalf("AuthNone Apply err=%v", err)
	}
	if got := header.Get("X-Trace"); got != "" {
		t.Fatalf("AuthNone 不得应用 ExtraHeaders: X-Trace=%q", got)
	}
}

func TestAuthNoneIsNotADefaultOrFallback(t *testing.T) {
	// 零值策略（未选择）保持现状：显式失败，不回落 AuthNone。
	header := http.Header{}
	if err := (Auth{}).Apply(header); err == nil || !strings.Contains(err.Error(), "认证凭据为空") {
		t.Fatalf("零值策略必须显式失败, err=%v", err)
	}
	if len(header) != 0 {
		t.Fatalf("失败路径不得写头: %v", header)
	}
	// 其余全部带凭据策略：空 token 仍无条件 fail-closed。
	for _, strategy := range []AuthStrategy{AuthBearer, AuthAnthropicAPIKey, AuthGeminiAPIKey} {
		header := http.Header{}
		err := (Auth{Strategy: strategy}).Apply(header)
		if err == nil || !strings.Contains(err.Error(), "认证凭据为空") {
			t.Fatalf("策略 %s 空 token 必须 fail-closed, err=%v", strategy, err)
		}
		if len(header) != 0 {
			t.Fatalf("策略 %s 空 token 失败路径不得写头: %v", strategy, header)
		}
	}
}

func TestConnectionAuthStrategyMatrix(t *testing.T) {
	cases := []struct {
		name      string
		protocol  Protocol
		profileID string
		want      AuthStrategy
	}{
		{"openai default", ProtocolOpenAI, "profile_gpt_openai_v1", AuthBearer},
		{"openai generic", ProtocolOpenAI, "profile_generic_openai_v1", AuthBearer},
		{"anthropic standard", ProtocolAnthropic, "profile_anthropic_anthropic_v1", AuthAnthropicAPIKey},
		{"anthropic deepseek", ProtocolAnthropic, "profile_deepseek_anthropic_v1", AuthAnthropicAPIKey},
		{"anthropic minimax", ProtocolAnthropic, "profile_minimax_anthropic_v1", AuthAnthropicAPIKey},
		{"anthropic volcengine", ProtocolAnthropic, "profile_volcengine_anthropic_v1", AuthAnthropicAPIKey},
		{"anthropic qwen", ProtocolAnthropic, "profile_qwen_anthropic_v1", AuthAnthropicAPIKey},
		{"anthropic generic", ProtocolAnthropic, "profile_generic_anthropic_v1", AuthAnthropicAPIKey},
		{"anthropic glm coding", ProtocolAnthropic, "profile_glm_coding_anthropic_v1", AuthBearer},
		{"anthropic moonshot", ProtocolAnthropic, "profile_moonshot_anthropic_v1", AuthBearer},
		{"gemini native", ProtocolGemini, "profile_gemini_native_v1beta", AuthGeminiAPIKey},
		{"gemini generic", ProtocolGemini, "profile_generic_gemini_v1beta", AuthGeminiAPIKey},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ConnectionAuthStrategy(tc.protocol, tc.profileID); got != tc.want {
				t.Fatalf("ConnectionAuthStrategy(%s,%s) = %s, want %s", tc.protocol, tc.profileID, got, tc.want)
			}
		})
	}
}
