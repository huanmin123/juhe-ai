package accountstransfer

import (
	"strings"
	"testing"
)

// TestImportRootAcceptsLegacyAPIVersions 锁定读取侧版本兼容：v1/v2 旧包
// 仍可导入（只含 API Key 行），写出侧固定 v3；未知版本明确拒绝。
func TestImportRootAcceptsLegacyAPIVersions(t *testing.T) {
	account := map[string]any{
		"providerCode": "gpt",
		"type":         "api_key",
		"status":       "active",
	}
	for _, version := range []int{1, 2, AccountImportProtocolVersion} {
		document := map[string]any{
			"type":     AccountImportProtocolType,
			"version":  float64(version),
			"accounts": []any{account},
		}
		var messages []string
		_, _, gotVersion, ok := validateImportRoot(document, &messages)
		if !ok || gotVersion != version {
			t.Fatalf("version=%d 应被接受：ok=%v got=%d messages=%v", version, ok, gotVersion, messages)
		}
	}

	var messages []string
	if _, _, _, ok := validateImportRoot(map[string]any{
		"type":     AccountImportProtocolType,
		"version":  float64(AccountImportProtocolVersion + 1),
		"accounts": []any{account},
	}, &messages); ok {
		t.Fatal("超出当前协议的 version 必须拒绝")
	}
	if joined := strings.Join(messages, "|"); !strings.Contains(joined, "version 必须是") {
		t.Fatalf("版本错误消息缺失：%v", messages)
	}
}
