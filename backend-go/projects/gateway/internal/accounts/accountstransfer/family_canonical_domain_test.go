package accountstransfer

// v5 族 canonical shared 的能力域不变量（设计 §7.1/§7.2）：协议字段只属于
// 对话域，五域由父表能力域唯一决定，导入不得把 shared 协议写入 canonical。

import (
	"strings"
	"testing"
)

func TestCanonicalFamilySharedDomainProtocols(t *testing.T) {
	chat, err := canonicalFamilyShared(&importAccountPlan{source: NormalizedImportAccount{
		capabilityDomain: "chat",
		protocols:        []string{"chat_completions", "responses"},
		testProtocol:     "responses",
	}})
	if err != nil {
		t.Fatalf("chat 域 canonical 失败：%v", err)
	}
	if !strings.Contains(chat, `"protocols"`) || !strings.Contains(chat, `"testProtocol"`) {
		t.Fatalf("chat canonical 应保留协议字段：%s", chat)
	}

	image, err := canonicalFamilyShared(&importAccountPlan{source: NormalizedImportAccount{
		capabilityDomain: "image",
		protocolFace:     "image",
	}})
	if err != nil {
		t.Fatalf("image 域 canonical 失败：%v", err)
	}
	if strings.Contains(image, `"protocols"`) || strings.Contains(image, `"testProtocol"`) {
		t.Fatalf("image canonical 不应出现协议键：%s", image)
	}

	for _, source := range []NormalizedImportAccount{
		{capabilityDomain: "image", protocols: []string{"images_json"}},
		{capabilityDomain: "image", testProtocol: "images_json"},
	} {
		if _, err := canonicalFamilyShared(&importAccountPlan{source: source}); err == nil ||
			!strings.Contains(err.Error(), "非对话域") {
			t.Fatalf("五域 shared 协议应拒绝：%v", err)
		}
	}

	// 空能力域按 chat 处理（导入侧缺省归一），不误报非对话域。
	emptyDomain, err := canonicalFamilyShared(&importAccountPlan{source: NormalizedImportAccount{
		protocols:    []string{"chat_completions"},
		testProtocol: "chat_completions",
	}})
	if err != nil || !strings.Contains(emptyDomain, "chat_completions") {
		t.Fatalf("空能力域应按 chat 保留协议：raw=%s err=%v", emptyDomain, err)
	}
}
