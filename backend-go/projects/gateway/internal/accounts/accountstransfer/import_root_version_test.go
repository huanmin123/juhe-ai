package accountstransfer

import (
	"strings"
	"testing"
)

// TestImportRootAcceptsOnlyV4 锁定读取侧版本契约（2026-12-01 账户协议单选，
// 不向后兼容）：只接受 v4；v1/v2/v3 旧包（没有协议字段，等于已不存在的
// 「全部面」）与超出当前协议的 version 一律明确拒绝并给出可操作文案。
func TestImportRootAcceptsOnlyV4(t *testing.T) {
	account := map[string]any{
		"providerCode": "gpt",
		"protocolFace": "chat_completions",
		"status":       "active",
	}
	var messages []string
	_, _, gotVersion, ok := validateImportRoot(map[string]any{
		"type":     AccountImportProtocolType,
		"version":  float64(AccountImportProtocolVersion),
		"accounts": []any{account},
	}, &messages)
	if !ok || gotVersion != AccountImportProtocolVersion {
		t.Fatalf("version=%d 应被接受：ok=%v got=%d messages=%v", AccountImportProtocolVersion, ok, gotVersion, messages)
	}

	for _, version := range []int{1, 2, 3, AccountImportProtocolVersion + 1} {
		messages = nil
		if _, _, _, ok := validateImportRoot(map[string]any{
			"type":     AccountImportProtocolType,
			"version":  float64(version),
			"accounts": []any{account},
		}, &messages); ok {
			t.Fatalf("version=%d 必须拒绝（只接受 v4）", version)
		}
		if joined := strings.Join(messages, "|"); !strings.Contains(joined, "version 必须是 4") || !strings.Contains(joined, "protocolFace") {
			t.Fatalf("version=%d 错误消息必须指明 v4 与 protocolFace：%v", version, messages)
		}
	}
}
