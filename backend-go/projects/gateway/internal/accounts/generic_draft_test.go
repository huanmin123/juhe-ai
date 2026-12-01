package accounts

// 2026-12-02 去供应商化批：草稿测试链的通用中转 Base URL 派生契约。

import (
	"testing"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
)

func TestDraftTestConnectionBaseURLGeneric(t *testing.T) {
	cases := []struct {
		name    string
		domain  string
		family  string
		face    string
		baseURL string
		want    string
	}{
		{
			name:    "openai chat 站点根派生 v1",
			domain:  contracts.DomainChat,
			face:    contracts.ProtocolFaceChatCompletions,
			baseURL: "https://relay.example",
			want:    "https://relay.example/v1",
		},
		{
			name:    "anthropic messages 站点根派生 v1",
			domain:  contracts.DomainChat,
			face:    contracts.ProtocolFaceMessages,
			baseURL: "https://relay.example/",
			want:    "https://relay.example/v1",
		},
		{
			name:    "gemini generate_content 站点根派生 v1beta",
			domain:  contracts.DomainChat,
			face:    contracts.ProtocolFaceGenerateContent,
			baseURL: "https://relay.example/v1/",
			want:    "https://relay.example/v1beta",
		},
		{
			name:    "五域媒体按 openai 族派生 v1",
			domain:  contracts.DomainVideo,
			face:    contracts.DomainVideo,
			baseURL: "https://relay.example/v1beta",
			want:    "https://relay.example/v1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := draftTestConnectionBaseURL(tc.domain, contracts.VendorGeneric, tc.family, tc.face, tc.baseURL)
			if got != tc.want {
				t.Fatalf("draft base url = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDraftTestConnectionBaseURLVendorUnchanged(t *testing.T) {
	const baseURL = "https://api.openai.com/v1"
	if got := draftTestConnectionBaseURL(contracts.DomainChat, "gpt", contracts.ProtocolFamilyOpenAI, contracts.ProtocolFaceChatCompletions, baseURL); got != baseURL {
		t.Fatalf("厂商账户 base url 不得改写：%q", got)
	}
}
