package proberepo

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
)

// 本文件原移植 Node storage/account-api-key-rotation.ts 的凭据池窄投影
// （accountApiKeyEntries / fingerprintAccountApiKey /
// isAccountApiKeyPoolIsolationEnabled）。账户多 key 退役（2026-12-10）后凭据
// 只接受单 `api_key`：池投影（api_keys/api_key_weights）、权重与池隔离判定
// 随 key 池机制退役，仅保留指纹（余额/诊断展示等仍需 HMAC 指纹）与凭据解密。

// SelectedAPIKey 提取账户凭据的唯一有效 API Key（去空白）；缺失返回空串。
// 多 key 池键（api_keys/api_key_weights）不再是凭据契约的一部分，读取侧
// 不做回落（W1-W3 已保证凭证写入面只接受单 api_key）。
func (s *Store) SelectedAPIKey(credentials map[string]any) string {
	return credentialKeyText(credentials, "api_key")
}

func credentialKeyText(credentials map[string]any, key string) string {
	if credentials == nil {
		return ""
	}
	if value, ok := credentials[key].(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

// FingerprintAPIKey 等价 fingerprintAccountApiKey（HMAC-SHA256(secret, key)）。
func (s *Store) FingerprintAPIKey(key string) string {
	mac := hmac.New(sha256.New, []byte(s.secret))
	mac.Write([]byte(key))
	return hex.EncodeToString(mac.Sum(nil))
}

// DecryptCredentials 等价 decryptJson<Record<string, unknown>>。
func (s *Store) DecryptCredentials(envelope string) (map[string]any, error) {
	var credentials map[string]any
	if err := accountcrypto.DecryptJSON(s.secret, envelope, &credentials); err != nil {
		return nil, err
	}
	return credentials, nil
}
