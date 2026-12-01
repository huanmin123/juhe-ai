package mockdata

// connectorPlansFor 的五域退役钉值（AI账户上游接口能力设计 §3.2，revision 30
// 清洗终态）：五域连接 plan 不带 modes（连接行不写 account_endpoint_modes，
// mock 造数后 upgrade 无可清洗行），健康检查形态按域常量回落；chat 域 plan
// 维持 lane ∩ preset 词表播种（既有语义）。

import (
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
)

func connectorPlansTestSeed(id, slug, domain string) *mockAccountSeed {
	seed := &mockAccountSeed{
		id:   id,
		slug: slug,
		// preset/vendor 留空走默认组合 gpt × gpt_openai_v1（registry
		// 对 chat/video/audio/image/embedding 域均有注册行）。
		domain: domain,
	}
	if domain == contracts.DomainRerank {
		// rerank 全平台仅 qwen DashScope 行注册（registry §1.1）。
		seed.vendor = contracts.VendorQwen
		seed.preset = contracts.PresetQwenDashScope
	}
	return seed
}

func TestConnectorPlansForRetiredDomainsOmitModes(t *testing.T) {
	for _, domain := range []string{
		contracts.DomainImage, contracts.DomainVideo, contracts.DomainAudio,
		contracts.DomainEmbedding, contracts.DomainRerank,
	} {
		seed := connectorPlansTestSeed("acc-"+domain, domain, domain)
		plans, err := connectorPlansFor(seed)
		if err != nil {
			t.Fatalf("域 %s 的连接计划应成功：%v", domain, err)
		}
		if len(plans) != 1 {
			t.Fatalf("域 %s 应产出单连接 plan：%d", domain, len(plans))
		}
		if plans[0].domain != domain {
			t.Fatalf("plan 域应与 seed 一致：%s != %s", plans[0].domain, domain)
		}
		if len(plans[0].modes) != 0 {
			t.Fatalf("五域 plan 不应携带 modes（revision 30 清洗终态）：%s %+v", domain, plans[0].modes)
		}
		if mode := preferredHealthModeForPlan(plans[0]); mode == "" {
			t.Fatalf("五域 plan 健康检查形态应落域常量记录值：%s", domain)
		} else if domain == contracts.DomainImage && mode != contracts.ModeImagesJSON {
			t.Fatalf("image 域健康检查形态应为 images_json：%s", mode)
		}
	}
}

func TestConnectorPlansForChatDomainKeepsModes(t *testing.T) {
	seed := connectorPlansTestSeed("acc-chat", "chat", contracts.DomainChat)
	plans, err := connectorPlansFor(seed)
	if err != nil {
		t.Fatalf("chat 域连接计划应成功：%v", err)
	}
	if len(plans) != 1 || len(plans[0].modes) == 0 {
		t.Fatalf("chat 域 plan 应维持 lane ∩ 词表播种：%+v", plans)
	}
	if mode := preferredHealthModeForPlan(plans[0]); mode != contracts.ModeResponsesSSE && mode != contracts.ModeChatJSON {
		t.Fatalf("chat 域健康检查形态应从 mode 交集选型：%s", mode)
	}
}

// TestAccountModesDeclaration 钉住 mock 账户凭据声明键（上游接口能力设计 §3）：
// chat 域取首个 chat plan 形态集（非空、推导落 chat），五域退役域恒 nil
// （凭据不落键，与 revision 30 清洗终态一致）。
func TestAccountModesDeclaration(t *testing.T) {
	chatSeed := connectorPlansTestSeed("acc-chat", "chat", contracts.DomainChat)
	chatPlans, err := connectorPlansFor(chatSeed)
	if err != nil {
		t.Fatalf("chat plan: %v", err)
	}
	declaration := accountModesDeclaration(chatPlans)
	if len(declaration) == 0 {
		t.Fatalf("chat 域 mock 账户凭据必须携带声明键（m2/v2 核验判 modes_missing）")
	}
	for _, mode := range declaration {
		if mode == "embeddings_json" || mode == "rerank_json" {
			t.Fatalf("chat 声明集不得与向量/重排混合：%v", declaration)
		}
	}
	for _, domain := range []string{
		contracts.DomainImage, contracts.DomainVideo, contracts.DomainAudio,
		contracts.DomainEmbedding, contracts.DomainRerank,
	} {
		seed := connectorPlansTestSeed("acc-"+domain, domain, domain)
		plans, err := connectorPlansFor(seed)
		if err != nil {
			t.Fatalf("域 %s plan: %v", domain, err)
		}
		if got := accountModesDeclaration(plans); got != nil {
			t.Fatalf("五域退役域 %s 凭据不得落声明键，got %v", domain, got)
		}
	}
	if got := accountModesDeclaration(nil); got != nil {
		t.Fatalf("无 plan 应返回 nil，got %v", got)
	}
}

// TestMockProtocolFace 钉住 mock 账户行的协议面（revision 41 协议单选终态）：
// chat 行恒为 preset 面声明的首面（gpt/deepseek 等多面档案 = chat_completions，
// anthropic = messages，gemini 原生 = generate_content），五域行 = 域名，结果
// 恒在九值词表内且与 capability_domain 一致。
func TestMockProtocolFace(t *testing.T) {
	cases := []struct {
		name   string
		domain string
		preset string
		want   string
	}{
		{"默认 gpt 多面档案取首面", contracts.DomainChat, "", contracts.ProtocolFaceChatCompletions},
		{"gpt 多面档案取首面", contracts.DomainChat, contracts.PresetGPTOpenAIV1, contracts.ProtocolFaceChatCompletions},
		{"anthropic 单面档案", contracts.DomainChat, contracts.PresetAnthropicV1, contracts.ProtocolFaceMessages},
		{"gemini 原生单面档案", contracts.DomainChat, contracts.PresetGeminiNativeV1Beta, contracts.ProtocolFaceGenerateContent},
		{"五域行落域名", contracts.DomainVideo, contracts.PresetVolcengineArk, contracts.ProtocolFaceVideo},
		{"五域行无 preset 亦落域名", contracts.DomainImage, "", contracts.ProtocolFaceImage},
		{"rerank 域", contracts.DomainRerank, contracts.PresetQwenDashScope, contracts.ProtocolFaceRerank},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			face := mockProtocolFace(testCase.domain, testCase.preset)
			if face != testCase.want {
				t.Fatalf("mockProtocolFace(%q, %q) = %q, want %q", testCase.domain, testCase.preset, face, testCase.want)
			}
			if !contracts.IsProtocolFace(face) {
				t.Fatalf("mock 账户 protocol_face %q 不在九值词表内", face)
			}
			domain := testCase.domain
			if domain == "" {
				domain = contracts.DomainChat
			}
			if got := contracts.ProtocolFaceDomain(face); got != domain {
				t.Fatalf("protocol_face %q 域 = %q, want %q", face, got, domain)
			}
		})
	}
}
