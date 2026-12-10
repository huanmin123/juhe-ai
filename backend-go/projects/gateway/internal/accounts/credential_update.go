package accounts

import "strings"

// Credential patch/merge semantics ported from
// backend/src/modules/accounts/account-credential-update.ts. 多 Key 池退役后
// （AI账户多key退役与批量多账户创建设计 §4）凭据只携带唯一 `api_key`：
// legacy 全记录提交即单 Key 全量语义，不再有池键替换分支；池键提交由
// NormalizeAccountCredentialsForWrite 的退役断言拒绝。

// applyAccountCredentialsPatch mirrors applyAccountCredentialsPatch: a JSON
// null patch value deletes the key from the current record; every other value
// overwrites. The merged record then flows through the regular
// NormalizeAccountCredentialsForWrite pipeline, so deletion of an optional
// field simply leaves it out of the re-derived output instead of failing the
// 不能为空 validations.
func applyAccountCredentialsPatch(current, patch Credentials) Credentials {
	credentials := Credentials{}
	for key, value := range current {
		credentials[key] = value
	}
	for key, value := range patch {
		if value == nil {
			delete(credentials, key)
			continue
		}
		credentials[key] = value
	}
	return credentials
}

// mergeAccountCredentialsForUpdate 是 legacy 全记录提交的凭据合并（API Key
// 单形态）：请求携带的键覆盖现值，未携带的可选字段保留现值；api_key 未携带
// （或提交为空）时保留现值，避免空提交把唯一凭据清空。
func mergeAccountCredentialsForUpdate(current, requested Credentials) Credentials {
	credentials := Credentials{}
	for key, value := range current {
		credentials[key] = value
	}
	for key, value := range requested {
		credentials[key] = value
	}
	preserveCredentialText(credentials, current, "base_url")
	preserveCredentialArray(credentials, current, "supported_endpoint_modes")
	preserveCredentialText(credentials, current, "api_key")
	return credentials
}

// preserveCredentialText mirrors preserveCredentialText: a non-empty text
// output value wins; otherwise the current text value is restored.
func preserveCredentialText(output, source Credentials, key string) {
	if hasCredentialText(output[key]) {
		return
	}
	if value := source[key]; hasCredentialText(value) {
		output[key] = value
	}
}

// preserveCredentialArray mirrors preserveCredentialArray: a non-empty array
// output value wins; otherwise the current array value is restored.
func preserveCredentialArray(output, source Credentials, key string) {
	if list, ok := output[key].([]any); ok && len(list) > 0 {
		return
	}
	if value, ok := source[key].([]any); ok && len(value) > 0 {
		output[key] = value
	}
}

// hasCredentialText mirrors hasCredentialText.
func hasCredentialText(value any) bool {
	text, ok := value.(string)
	return ok && strings.TrimSpace(text) != ""
}
