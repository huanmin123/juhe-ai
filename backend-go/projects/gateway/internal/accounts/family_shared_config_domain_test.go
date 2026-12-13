package accounts

// 父表 canonical shared_config 的能力域不变量（AI账户父子账户与多Key容器设计
// §7.1/§7.2）：协议字段只属于对话域；五域由父表 capabilityDomain +
// connection_preset_code 唯一决定，创建路径不得把客户端协议字段写入 canonical。

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

func TestFamilySharedConfigFromCreateInputDomainProtocols(t *testing.T) {
	testProtocol := "responses"
	chatRaw, err := familySharedConfigFromCreateInput(CreateInput{
		CapabilityDomain: accountscore.CapabilityDomainChat,
		Protocols:        []string{"chat_completions", "responses"},
		TestProtocol:     &testProtocol,
		ProtocolFace:     ptrString("responses"),
	})
	if err != nil {
		t.Fatalf("chat 域构建失败：%v", err)
	}
	var chat accountscore.FamilySharedConfig
	if err := json.Unmarshal([]byte(chatRaw), &chat); err != nil {
		t.Fatalf("解析 chat canonical 失败：%v", err)
	}
	if len(chat.Protocols) != 2 || chat.TestProtocol != "responses" {
		t.Fatalf("chat canonical 协议不符：%+v", chat)
	}

	// 五域即使收到 protocolFace（连接身份）也不得落 shared 协议字段。
	imageRaw, err := familySharedConfigFromCreateInput(CreateInput{
		CapabilityDomain: "image",
		ProtocolFace:     ptrString("image"),
		SupportedModelItems: []accountscore.SupportedModelInput{
			{Model: "gpt-image-1", MatchMode: accountscore.SupportMatchModeExact},
		},
		HealthCheckModel: ptrString("gpt-image-1"),
	})
	if err != nil {
		t.Fatalf("image 域构建失败：%v", err)
	}
	if strings.Contains(imageRaw, `"protocols"`) || strings.Contains(imageRaw, `"testProtocol"`) {
		t.Fatalf("image canonical 不应出现协议键：%s", imageRaw)
	}

	// 五域显式提交协议字段：400 且不生成 canonical；空串 testProtocol 放行。
	_, err = familySharedConfigFromCreateInput(CreateInput{
		CapabilityDomain: "image",
		Protocols:        []string{"images_json"},
	})
	var validation *ValidationError
	if err == nil || !errors.As(err, &validation) || !strings.Contains(validation.Error(), "非对话域") {
		t.Fatalf("image 域显式 protocols 应返回非对话域 ValidationError：%v", err)
	}
	_, err = familySharedConfigFromCreateInput(CreateInput{
		CapabilityDomain: "image",
		TestProtocol:     ptrString("images_json"),
	})
	if err == nil || !errors.As(err, &validation) || !strings.Contains(validation.Error(), "非对话域") {
		t.Fatalf("image 域显式 testProtocol 应返回非对话域 ValidationError：%v", err)
	}
	emptyTest := ""
	emptyRaw, err := familySharedConfigFromCreateInput(CreateInput{
		CapabilityDomain: "image",
		TestProtocol:     &emptyTest,
	})
	if err != nil || strings.Contains(emptyRaw, `"testProtocol"`) {
		t.Fatalf("image 域空串 testProtocol 应放行且不落键：raw=%s err=%v", emptyRaw, err)
	}

	// chat 域仅提交 protocolFace：按 testProtocol 别名补齐 protocols。
	faceOnlyRaw, err := familySharedConfigFromCreateInput(CreateInput{
		CapabilityDomain: accountscore.CapabilityDomainChat,
		ProtocolFace:     ptrString("responses"),
	})
	if err != nil {
		t.Fatalf("chat protocolFace-only 构建失败：%v", err)
	}
	var faceOnly accountscore.FamilySharedConfig
	if err := json.Unmarshal([]byte(faceOnlyRaw), &faceOnly); err != nil {
		t.Fatalf("解析 chat protocolFace-only canonical 失败：%v", err)
	}
	if faceOnly.TestProtocol != "responses" || len(faceOnly.Protocols) != 1 || faceOnly.Protocols[0] != "responses" {
		t.Fatalf("chat protocolFace-only 应补齐协议：%+v", faceOnly)
	}
}
