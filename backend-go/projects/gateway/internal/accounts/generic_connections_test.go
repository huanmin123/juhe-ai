package accounts

// 2026-12-02 账户去供应商化与多协议支持：创建连接解析的纯函数契约。

import (
	"errors"
	"slices"
	"testing"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
)

func TestResolveCreateConnectionsGenericMultiProtocol(t *testing.T) {
	plan, err := resolveCreateConnections(contracts.DomainChat, contracts.VendorGeneric, "",
		[]string{
			contracts.ProtocolFaceChatCompletions,
			contracts.ProtocolFaceResponses,
			contracts.ProtocolFaceMessages,
		},
		"", contracts.ProtocolFaceMessages, "https://relay.example/v1/")
	if err != nil {
		t.Fatal(err)
	}
	if plan.siteRoot != "https://relay.example" {
		t.Fatalf("站点根归一 = %q", plan.siteRoot)
	}
	if plan.testProtocol != contracts.ProtocolFaceMessages {
		t.Fatalf("测试协议 = %q", plan.testProtocol)
	}
	if got, want := plan.credentialBaseURL(), "https://relay.example"; got != want {
		t.Fatalf("凭据影子 base_url = %q, want %q", got, want)
	}
	if len(plan.connections) != 2 {
		t.Fatalf("连接数 = %d, want 2（openai + anthropic 每族一条）", len(plan.connections))
	}
	byPreset := map[string]resolvedConnection{}
	for _, connection := range plan.connections {
		byPreset[connection.preset] = connection
	}
	openai, ok := byPreset[contracts.PresetGenericOpenAIV1]
	if !ok {
		t.Fatalf("缺少 openai 族连接：%+v", plan.connections)
	}
	if openai.baseURL != "https://relay.example/v1" {
		t.Fatalf("openai 连接 base_url = %q", openai.baseURL)
	}
	if !slices.Equal(openai.modes, []string{
		contracts.ModeChatJSON, contracts.ModeChatSSE, contracts.ModeResponsesJSON, contracts.ModeResponsesSSE,
	}) {
		t.Fatalf("openai 连接 modes = %v", openai.modes)
	}
	anthropic, ok := byPreset[contracts.PresetGenericAnthropicV1]
	if !ok {
		t.Fatalf("缺少 anthropic 族连接：%+v", plan.connections)
	}
	if anthropic.baseURL != "https://relay.example/v1" {
		t.Fatalf("anthropic 连接 base_url = %q", anthropic.baseURL)
	}
	if !slices.Equal(anthropic.modes, []string{contracts.ModeMessageTokenCounting, contracts.ModeMessagesJSON, contracts.ModeMessagesSSE}) {
		t.Fatalf("anthropic 连接 modes = %v", anthropic.modes)
	}
	if plan.healthConnection.preset != contracts.PresetGenericAnthropicV1 {
		t.Fatalf("健康连接应取测试协议所属族：%q", plan.healthConnection.preset)
	}
}

func TestResolveCreateConnectionsGenericGeminiDerivesV1Beta(t *testing.T) {
	plan, err := resolveCreateConnections(contracts.DomainChat, contracts.VendorGeneric, "",
		[]string{contracts.ProtocolFaceGenerateContent}, "", contracts.ProtocolFaceGenerateContent,
		"https://relay.example")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.connections) != 1 || plan.connections[0].preset != contracts.PresetGenericGeminiV1Beta {
		t.Fatalf("gemini 连接 = %+v", plan.connections)
	}
	if plan.connections[0].baseURL != "https://relay.example/v1beta" {
		t.Fatalf("gemini 连接 base_url = %q", plan.connections[0].baseURL)
	}
	if !slices.Equal(plan.connections[0].modes, []string{
		contracts.ModeCountTokens, contracts.ModeEmbedContent,
		contracts.ModeGenerateContentJSON, contracts.ModeGenerateContentSSE,
		contracts.ModeInteractionsJSON, contracts.ModeInteractionsSSE,
	}) {
		t.Fatalf("gemini 连接 modes = %v", plan.connections[0].modes)
	}
}

func TestResolveCreateConnectionsGenericDefaultChatAndFiveDomains(t *testing.T) {
	plan, err := resolveCreateConnections(contracts.DomainChat, contracts.VendorGeneric, "",
		nil, "", "", "https://relay.example")
	if err != nil {
		t.Fatal(err)
	}
	if plan.testProtocol != contracts.ProtocolFaceChatCompletions || len(plan.connections) != 1 {
		t.Fatalf("缺省协议 = %q，连接数 = %d", plan.testProtocol, len(plan.connections))
	}

	image, err := resolveCreateConnections(contracts.DomainImage, contracts.VendorGeneric, "",
		nil, "", "", "https://relay.example")
	if err != nil {
		t.Fatal(err)
	}
	if image.testProtocol != contracts.DomainImage || image.healthConnection.preset != contracts.PresetGenericOpenAIV1 {
		t.Fatalf("五域通用账户 plan = %+v", image)
	}
	if image.connections[0].baseURL != "https://relay.example/v1" {
		t.Fatalf("五域连接 base_url = %q", image.connections[0].baseURL)
	}
}

func TestResolveCreateConnectionsRejectsInvalidSelections(t *testing.T) {
	// 测试协议必须 ∈ 支持协议集合。
	if _, err := resolveCreateConnections(contracts.DomainChat, contracts.VendorGeneric, "",
		[]string{contracts.ProtocolFaceChatCompletions}, "", contracts.ProtocolFaceMessages,
		"https://relay.example"); err == nil {
		t.Fatal("跨集合测试协议必须拒绝")
	} else {
		var validation *ValidationError
		if !errors.As(err, &validation) || validation.Message != "测试协议必须属于支持协议" {
			t.Fatalf("错误语义 = %v", err)
		}
	}
	// 十家厂商不允许跨协议族多协议。
	if _, err := resolveCreateConnections(contracts.DomainChat, contracts.VendorGPT, "",
		[]string{contracts.ProtocolFaceChatCompletions, contracts.ProtocolFaceMessages}, "", "",
		"https://api.openai.com/v1"); err == nil {
		t.Fatal("厂商账户跨族多协议必须拒绝")
	}
	// 未声明的面（generic_openai_v1 不声明 messages）。
	if _, err := resolveCreateConnections(contracts.DomainChat, contracts.VendorGeneric, "",
		[]string{contracts.ProtocolFaceMessages}, "", "", "https://relay.example"); err != nil {
		t.Fatalf("messages 应解析到 anthropic 族而非 openai 面：%v", err)
	}
	// 缺 Base URL 的通用账户必须拒绝。
	if _, err := resolveCreateConnections(contracts.DomainChat, contracts.VendorGeneric, "",
		nil, "", "", "  "); err == nil {
		t.Fatal("通用账户缺少 Base URL 必须拒绝")
	}
}
