package gatewaydispatch

import (
	"testing"
)

// HistoryPrepPolicyForRequest 取值表测试（调度内核通用化批次 3b，
// docs/functions/调度内核通用化设计.md §5.4）。OAuth 账户退场后账户已收敛为
// API Key 单形态，策略只按请求 compat / endpoint family 计算；本表保留不同
// 供应商/profile 形状作为「账户形状不影响判定」的负例。
func TestHistoryPrepPolicyForRequest(t *testing.T) {
	apiKey := testAccounts("prep-policy-a")[0]
	gptShape := testAccounts("prep-policy-o")[0]
	gptShape.VendorCode = "gpt"
	gptShape.ProtocolCode = "openai"
	gptShape.ProtocolVersion = "v1"
	gptShape.ProviderProtocolProfileID = GPTOpenAIV1ProfileID
	// 空 vendor 形状：与其它形状同值（不再有 OAuth 供应商资格分支）。
	emptyVendorShape := gptShape
	emptyVendorShape.ID = "prep-policy-o-empty"
	emptyVendorShape.VendorCode = ""
	// xAI（Grok）形状：协议码同为 openai，判定仍与形状无关。
	xaiShape := gptShape
	xaiShape.ID = "prep-policy-o-xai"
	xaiShape.VendorCode = "xai"
	xaiShape.ProviderProtocolProfileID = "profile_xai_openai_v1"

	cases := []struct {
		name    string
		account AccountCandidate
		compat  string
		family  string
		want    HistoryPrepPolicy
	}{
		{
			name:    "SDK→API Key：compat 为空",
			account: apiKey, compat: "", family: "responses",
			want: HistoryPrepPolicy{Front: HistoryPrepStagePreserve, Adapter: HistoryPrepStagePreserve, Post: HistoryPrepStagePreserve, SkipIfProcessed: false},
		},
		{
			name:    "SDK→API Key：非 codex 兼容 + chat 族",
			account: apiKey, compat: "openai_standard", family: "chat",
			want: HistoryPrepPolicy{Front: HistoryPrepStagePreserve, Adapter: HistoryPrepStagePreserve, Post: HistoryPrepStagePreserve, SkipIfProcessed: false},
		},
		{
			name:    "Codex→API Key：codex_responses + responses 族",
			account: apiKey, compat: "codex_responses", family: "responses",
			want: HistoryPrepPolicy{Front: HistoryPrepStageSanitizeInline, Adapter: HistoryPrepStagePreserve, Post: HistoryPrepStageSanitize, SkipIfProcessed: true},
		},
		{
			name:    "Codex（gpt 形状）：codex_responses + responses 族同 Codex→API Key 行",
			account: gptShape, compat: "codex_responses", family: "responses",
			want: HistoryPrepPolicy{Front: HistoryPrepStageSanitizeInline, Adapter: HistoryPrepStagePreserve, Post: HistoryPrepStageSanitize, SkipIfProcessed: true},
		},
		{
			name:    "gpt 形状：compat 非空非 codex_responses → 全 preserve",
			account: gptShape, compat: "openai_standard", family: "responses",
			want: HistoryPrepPolicy{Front: HistoryPrepStagePreserve, Adapter: HistoryPrepStagePreserve, Post: HistoryPrepStagePreserve, SkipIfProcessed: false},
		},
		{
			name:    "gpt 形状：compat 为空 → 全 preserve",
			account: gptShape, compat: "", family: "chat",
			want: HistoryPrepPolicy{Front: HistoryPrepStagePreserve, Adapter: HistoryPrepStagePreserve, Post: HistoryPrepStagePreserve, SkipIfProcessed: false},
		},
		{
			name:    "Chat bridge 形态：codex_responses compat 但非 responses 族 → 全 preserve",
			account: apiKey, compat: "codex_responses", family: "chat",
			want: HistoryPrepPolicy{Front: HistoryPrepStagePreserve, Adapter: HistoryPrepStagePreserve, Post: HistoryPrepStagePreserve, SkipIfProcessed: false},
		},
		{
			name:    "gpt 形状：codex_responses compat 但非 responses 族 → 全 preserve",
			account: gptShape, compat: "codex_responses", family: "chat",
			want: HistoryPrepPolicy{Front: HistoryPrepStagePreserve, Adapter: HistoryPrepStagePreserve, Post: HistoryPrepStagePreserve, SkipIfProcessed: false},
		},
		{
			name:    "空 vendor 形状：codex_responses + responses 族同 Codex→API Key 行",
			account: emptyVendorShape, compat: "codex_responses", family: "responses",
			want: HistoryPrepPolicy{Front: HistoryPrepStageSanitizeInline, Adapter: HistoryPrepStagePreserve, Post: HistoryPrepStageSanitize, SkipIfProcessed: true},
		},
		{
			name:    "xAI 形状：codex_responses + responses 族同 Codex→API Key 行",
			account: xaiShape, compat: "codex_responses", family: "responses",
			want: HistoryPrepPolicy{Front: HistoryPrepStageSanitizeInline, Adapter: HistoryPrepStagePreserve, Post: HistoryPrepStageSanitize, SkipIfProcessed: true},
		},
		{
			name:    "xAI 形状：compat 为空 → 全 preserve",
			account: xaiShape, compat: "", family: "chat",
			want: HistoryPrepPolicy{Front: HistoryPrepStagePreserve, Adapter: HistoryPrepStagePreserve, Post: HistoryPrepStagePreserve, SkipIfProcessed: false},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := HistoryPrepPolicyForRequest(tc.account, tc.compat, tc.family)
			if got != tc.want {
				t.Fatalf("policy = %+v, want %+v", got, tc.want)
			}
		})
	}
}
