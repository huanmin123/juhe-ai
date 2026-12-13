package accountstransfer

import (
	"strings"
	"testing"
)

// TestImportRootAcceptsV4AndV5 锁定读取侧版本契约：接受 v4 与 v5；v1/v2/v3
// 旧包（没有协议字段，等于已不存在的「全部面」）与 v6+ 一律明确拒绝并给出
// 可操作文案。v5 的 families 段只在 v5 文档中生效。
func TestImportRootAcceptsV4AndV5(t *testing.T) {
	account := map[string]any{
		"providerCode": "gpt",
		"protocolFace": "chat_completions",
		"status":       "active",
	}
	for _, version := range []int{AccountImportProtocolVersion, AccountImportProtocolVersionFamily} {
		messages := []string{}
		_, _, _, gotVersion, ok := validateImportRoot(map[string]any{
			"type":     AccountImportProtocolType,
			"version":  float64(version),
			"accounts": []any{account},
		}, &messages)
		if !ok || gotVersion != version {
			t.Fatalf("version=%d 应被接受：ok=%v got=%d messages=%v", version, ok, gotVersion, messages)
		}
	}

	for _, version := range []int{1, 2, 3, AccountImportProtocolVersionFamily + 1} {
		messages := []string{}
		if _, _, _, _, ok := validateImportRoot(map[string]any{
			"type":     AccountImportProtocolType,
			"version":  float64(version),
			"accounts": []any{account},
		}, &messages); ok {
			t.Fatalf("version=%d 必须拒绝（只接受 v4/v5）", version)
		}
		if joined := strings.Join(messages, "|"); !strings.Contains(joined, "version 必须是") || !strings.Contains(joined, "protocolFace") {
			t.Fatalf("version=%d 错误消息必须指明协议版本与 protocolFace：%v", version, messages)
		}
	}

	messages := []string{}
	if _, _, _, _, ok := validateImportRoot(map[string]any{
		"type":    AccountImportProtocolType,
		"version": float64(AccountImportProtocolVersion),
		"families": []any{
			map[string]any{"members": []any{account}},
		},
	}, &messages); ok {
		t.Fatal("v4 文档携带 families 必须拒绝")
	}
	if joined := strings.Join(messages, "|"); !strings.Contains(joined, "families 仅支持 version 5") {
		t.Fatalf("v4 families 拒绝文案不一致：%v", messages)
	}
}
