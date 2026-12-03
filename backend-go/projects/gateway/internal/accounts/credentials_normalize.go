package accounts

import (
	"encoding/json"
	"fmt"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-platform/requestoverride"
)

// Credentials write normalization (第 1 段): the port of
// backend/src/storage/account-credentials-normalization.ts. Every write of
// accounts.credentials_encrypted funnels through
// NormalizeAccountCredentialsForWrite: unknown-key rejection, per-type
// required/optional field handling, endpoint-mode defaults via the credential
// driver registry, policy attachments and the overall JSON size cap. The
// output seals through the shared AES v1 envelope (crypto.go EncryptJSON).

const (
	accountCredentialBaseURLMaxBytes  = 2048
	accountCredentialSecretMaxBytes   = 16 * 1024
	accountCredentialMetadataMaxBytes = 4096
	accountCredentialsJSONMaxBytes    = 32 * 1024
	accountAPIKeyListMaxItems         = 10
)

var apiKeyAccountCredentialKeys = map[string]bool{
	"api_key": true, "api_keys": true, "api_key_strategy": true, "api_key_weights": true,
	"base_url": true, "supported_endpoint_modes": true, "service_tier_override": true,
	"reasoning_effort_override": true, "error_handling_rules": true,
	"error_handling_rule_overrides": true, "response_inspection_rules": true,
	"quota_recovery_policy": true,
	// M6 火山语音（契约 §9.2）：语音应用双值凭据（openspeech 语音服务域与
	// ark API Key 独立），仅 volcengine 账户写入有效（下方按 provider 放行），
	// 缺失即该账户无 audio_speech 能力（opt-in 端点模式 + 派发时显式失败）。
	"speech_appid": true, "speech_token": true,
}

var deprecatedAccountCredentialKeys = map[string]bool{
	"codex_responses_safe_repair_enabled":      true,
	"codex_responses_strict_intercept_enabled": true,
}

// EndpointModeDefaultContext 下沉中立层 accountscore（accountstransfer 的
// 凭据归一化端口签名复用同一契约），门面保留别名；原方法面改为自由函数
// （Go 不允许在别名上定义方法），行为逐字节一致。
type EndpointModeDefaultContext = accountscore.EndpointModeDefaultContext

// endpointModeContextOf 把写入上下文投影为门面私有形态：协议 code/version
// 与档案 ID 一律由 preset 派生（协议族单选后 preset 是唯一协议事实来源）。
func endpointModeContextOf(c EndpointModeDefaultContext) endpointModeDefaultContext {
	predicate := accountscore.ProtocolPredicateForPreset(c.Preset)
	return endpointModeDefaultContext{
		providerCode:              c.ProviderCode,
		protocolCode:              predicate.ProtocolCode,
		protocolVersion:           predicate.ProtocolVersion,
		providerProtocolProfileID: predicate.ProviderProtocolProfileID,
	}
}

// NormalizeAccountCredentialsForWrite 是账户凭据写入的唯一入口（API Key
// 单形态）：未知键拒绝、API Key/Base URL 必填、chat 域端点形态按 preset
// 派生（五域不落声明键）、策略与请求覆盖校验、整体 JSON 大小上限。OAuth
// 凭据形态已随 OAuth 账户退场删除。
func NormalizeAccountCredentialsForWrite(value Credentials, defaults *EndpointModeDefaultContext) (Credentials, error) {
	if defaults == nil {
		defaults = &EndpointModeDefaultContext{
			ProviderCode: accountscore.GptVendorCode,
			Preset:       contracts.PresetGPTOpenAIV1,
		}
	}
	input, err := accountCredentialsRecord(value)
	if err != nil {
		return nil, err
	}
	input = stripDeprecatedAccountCredentialKeys(input)
	// 五域声明面退役（AI账户上游接口能力设计 §3）：image/audio/video/
	// embedding/rerank 账户的凭据不落 supported_endpoint_modes 键——入口即剥，
	// 历史/混合输入（含显式 null、非数组、未知值）随归一化静默剥离，不再触发
	// 「上游接口能力必须是数组」等值域错误；chat（含空串缺省）保持既有语义。
	if accountscore.EndpointModesDeclarationRetired(defaults.CapabilityDomain) {
		delete(input, "supported_endpoint_modes")
	}
	if err := assertKnownInputKeys(input, apiKeyAccountCredentialKeys, "账户凭据"); err != nil {
		return nil, err
	}
	normalized, err := normalizeAPIKeyAccountCredentials(input, *defaults)
	if err != nil {
		return nil, err
	}
	return canonicalizeNormalizedCredentials(normalized)
}

// genericAudioJobEndpointModeUnsupportedMessage 是通用中转账户显式声明长音频
// 异步任务端点（audio_job_*）的 400 文案（T287 创建入口契约）。
const genericAudioJobEndpointModeUnsupportedMessage = "通用中转账户不支持长音频异步任务（audio_job_*）：该形态仅通义百炼、火山引擎语音协议支持"

// assertGenericAudioJobEndpointModeDeclaration 拒绝通用中转账户在声明集里
// 显式提交长音频异步任务端点（audio_job_create / get / content / cancel，
// T287）：长转写只由通义百炼 / 火山引擎语音协议的 adapter 承接，通用中转
// 账户没有对应 adapter。仅显式数组里的四个 audio_job_* 值触发拒绝；非数组、
// null 与未知值保持五域声明面退役口径的静默剥离语义（调用方负责剥离）。
func assertGenericAudioJobEndpointModeDeclaration(providerCode string, value any) error {
	if normalizeProviderToken(providerCode) != contracts.VendorGeneric {
		return nil
	}
	modes := credentialEndpointModes(Credentials{"supported_endpoint_modes": value})
	for _, mode := range modes {
		switch mode {
		case contracts.ModeAudioJobCreate, contracts.ModeAudioJobGet,
			contracts.ModeAudioJobContent, contracts.ModeAudioJobCancel:
			return &ValidationError{Message: genericAudioJobEndpointModeUnsupportedMessage}
		}
	}
	return nil
}

func accountCredentialsRecord(value Credentials) (map[string]any, error) {
	if value == nil {
		return map[string]any{}, nil
	}
	return map[string]any(value), nil
}

func stripDeprecatedAccountCredentialKeys(input map[string]any) map[string]any {
	found := false
	for key := range input {
		if deprecatedAccountCredentialKeys[key] {
			found = true
			break
		}
	}
	if !found {
		return input
	}
	sanitized := make(map[string]any, len(input))
	for key, value := range input {
		if deprecatedAccountCredentialKeys[key] {
			continue
		}
		sanitized[key] = value
	}
	return sanitized
}

func normalizeAPIKeyAccountCredentials(input map[string]any, defaults EndpointModeDefaultContext) (Credentials, error) {
	baseURL, err := requiredCredentialTextInput(input["base_url"], "Base URL", accountCredentialBaseURLMaxBytes)
	if err != nil {
		return nil, err
	}
	if err := assertSafeUpstreamBaseURL(baseURL); err != nil {
		return nil, err
	}
	apiKeys, err := normalizeAPIKeyCredentialList(input)
	if err != nil {
		return nil, err
	}
	credentials := Credentials{
		"api_key":  apiKeys[0],
		"base_url": baseURL,
	}
	// 五域声明面退役（设计 §3）：五域账户不落 supported_endpoint_modes 键，
	// 也不按 driver 缺省集播种；chat（含空串缺省）保持既有归一化。
	if !accountscore.EndpointModesDeclarationRetired(defaults.CapabilityDomain) {
		modes, err := normalizeEndpointModesForWrite(credentialField(input, "supported_endpoint_modes"), endpointModeContextOf(defaults))
		if err != nil {
			return nil, err
		}
		credentials["supported_endpoint_modes"] = modes
	}
	if len(apiKeys) > 1 {
		credentials["api_keys"] = anyStrings(apiKeys)
		strategy := normalizeAPIKeyStrategy(credentialField(input, "api_key_strategy").value)
		credentials["api_key_strategy"] = strategy
		if strategy == "weighted_round_robin" {
			weights, err := normalizeAPIKeyWeights(credentialField(input, "api_key_weights").value, len(apiKeys))
			if err != nil {
				return nil, err
			}
			credentials["api_key_weights"] = weights
		}
	}
	if err := normalizeAccountCredentialPolicies(input, credentials); err != nil {
		return nil, err
	}
	if err := normalizeGPTAccountRequestOverrides(input, credentials, defaults); err != nil {
		return nil, err
	}
	if err := normalizeVolcengineSpeechCredentials(input, credentials, defaults); err != nil {
		return nil, err
	}
	if err := assertAccountCredentialsJSONSize(credentials); err != nil {
		return nil, err
	}
	return credentials, nil
}

// normalizeVolcengineSpeechCredentials 放行 volcengine 账户的语音应用双值
// 凭据（M6，契约 §9.2：speech_appid/speech_token，均为可选——缺失即该账户
// 不承接 audio_speech 请求，能力由派发时显式失败表达，不在写入面强制）。
// 仅 volcengine provider 消费；其它 provider 的同名字段按无效输入拒绝
// （allowlist 全局放行 + 此处按 provider 过滤本 provider 专用凭据字段）。
// GPT request overrides 的 service_tier_override / reasoning_effort_override
// 值域由协议族全集（shared/platform requestoverride）在写入面归一化执行，
// 不再有 provider 门控，与本函数的 provider 过滤无对应关系。
func normalizeVolcengineSpeechCredentials(input map[string]any, credentials Credentials, defaults EndpointModeDefaultContext) error {
	if endpointModeContextOf(defaults).providerCode != "volcengine" {
		if _, hasAppID := input["speech_appid"]; hasAppID {
			return &ValidationError{Message: "speech_appid 仅火山方舟账户支持"}
		}
		if _, hasToken := input["speech_token"]; hasToken {
			return &ValidationError{Message: "speech_token 仅火山方舟账户支持"}
		}
		return nil
	}
	if err := copyOptionalCredentialText(input, credentials, "speech_appid", "火山语音 App ID", accountCredentialMetadataMaxBytes); err != nil {
		return err
	}
	return copyOptionalCredentialText(input, credentials, "speech_token", "火山语音 Access Token", accountCredentialSecretMaxBytes)
}

// credentialField renders the optionalValue tri-state from the raw record.
func credentialField(input map[string]any, key string) optionalValue {
	value, present := input[key]
	return optionalValue{value: value, present: present}
}

func anyStrings(values []string) []any {
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	return out
}

func normalizeAPIKeyCredentialList(input map[string]any) ([]string, error) {
	rawList, listPresent := input["api_keys"].([]any)
	var sourceValues []any
	if listPresent && len(rawList) > 0 {
		sourceValues = rawList
	} else if apiKey, present := input["api_key"]; present {
		sourceValues = []any{apiKey}
	} else {
		sourceValues = []any{nil}
	}
	if len(sourceValues) > accountAPIKeyListMaxItems {
		return nil, &ValidationError{Message: fmt.Sprintf("单个账户最多配置 %d 个 API Key", accountAPIKeyListMaxItems)}
	}
	output := []string{}
	seen := map[string]bool{}
	for _, value := range sourceValues {
		key, err := requiredCredentialTextInput(value, "API Key", accountCredentialSecretMaxBytes)
		if err != nil {
			return nil, err
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		output = append(output, key)
	}
	if len(output) == 0 {
		return nil, &ValidationError{Message: "API Key不能为空"}
	}
	return output, nil
}

func normalizeAPIKeyStrategy(value any) string {
	switch value {
	case "failover":
		return "failover"
	case "weighted_round_robin":
		return "weighted_round_robin"
	case "round_robin":
		return "round_robin"
	}
	return "failover"
}

func normalizeAPIKeyWeights(value any, count int) ([]any, error) {
	list, _ := value.([]any)
	output := make([]any, 0, count)
	for index := 0; index < count; index++ {
		weight, err := normalizeAPIKeyWeight(list, index)
		if err != nil {
			return nil, err
		}
		output = append(output, weight)
	}
	return output, nil
}

func normalizeAPIKeyWeight(list []any, index int) (float64, error) {
	if index >= len(list) || list[index] == nil {
		return 1, nil
	}
	number, ok := list[index].(float64)
	if !ok || number != float64(int64(number)) || number < 1 || number > 100 {
		return 0, &ValidationError{Message: "API Key 权重必须是 1-100 之间的整数"}
	}
	return number, nil
}

func normalizeAccountCredentialPolicies(input map[string]any, credentials Credentials) error {
	var accountRuleCount int
	if raw, present := input["error_handling_rules"]; present {
		rules, err := normalizeAccountErrorHandlingRules(raw)
		if err != nil {
			return err
		}
		credentials["error_handling_rules"] = rules
		accountRuleCount = len(rules)
	}
	if raw, present := input["error_handling_rule_overrides"]; present {
		// DD2-D4：replace 的 rule_index 指向同次提交的账户规则下标，以本次写
		// 入的 rules 数量为上界；越界即系统额度规则被无声抑制且无替换体（退化
		// 为 delete），写面 400 拒绝。
		overrides, err := normalizeAccountErrorPolicyOverridesForWrite(raw, accountRuleCount)
		if err != nil {
			return err
		}
		credentials["error_handling_rule_overrides"] = overrides
	}
	if raw, present := input["response_inspection_rules"]; present {
		rules, err := normalizeAccountResponseInspectionRules(raw)
		if err != nil {
			return err
		}
		credentials["response_inspection_rules"] = rules
	}
	if raw, present := input["quota_recovery_policy"]; present {
		policy, err := normalizeQuotaRecoveryPolicy(raw)
		if err != nil {
			return err
		}
		credentials["quota_recovery_policy"] = policy
	}
	return nil
}

// normalizeGPTAccountRequestOverrides 是 service_tier_override /
// reasoning_effort_override 的写入面校验（2026-10-18 简化定案）：只做
// 「凭据 token 形状 + 协议族值域全集」（单一真源 shared/platform
// requestoverride，值域按账户协议族判定，不读供应商模型目录）——最终上游
// 模型是否声明该档位由运行时决定（思考级别按档位序向下兼容降级、服务等级
// 不支持时跳过），模型目录只在运行时参与，本函数不是目录门禁。
// Gemini Interactions-only 守卫在同处执行：账户最终端点能力显式声明且不含
// 任何 GenerateContent 形态时请求覆盖不可配置（错误文案与归档目录断言逐字
// 一致）；service_tier_override=default 是「强制标准档」哨兵，语义族无关，
// 恒可保存，不要求该族声明任何档位。
func normalizeGPTAccountRequestOverrides(input map[string]any, credentials Credentials, context EndpointModeDefaultContext) error {
	_, hasServiceTier := input["service_tier_override"]
	_, hasReasoningEffort := input["reasoning_effort_override"]
	if !hasServiceTier && !hasReasoningEffort {
		return nil
	}
	if modes, ok := credentials["supported_endpoint_modes"].([]string); ok &&
		context.ProviderCode == geminiProviderCode &&
		!containsString(modes, "generate_content_json") && !containsString(modes, "generate_content_sse") {
		return &ValidationError{Message: "Interactions-only Gemini 账户不能配置 GenerateContent 请求覆盖"}
	}
	serviceTier, err := optionalCredentialToken(credentialField(input, "service_tier_override"), "服务等级覆盖")
	if err != nil {
		return err
	}
	reasoningEffort, err := optionalCredentialToken(credentialField(input, "reasoning_effort_override"), "思考级别覆盖")
	if err != nil {
		return err
	}
	family := requestoverride.FamilyOf(context.ProviderCode, accountscore.ProtocolPredicateForPreset(context.Preset).ProtocolCode)
	if serviceTier != "" && serviceTier != "default" && !requestoverride.SupportsServiceTier(family, serviceTier) {
		return &ValidationError{Message: "服务等级覆盖无效"}
	}
	if reasoningEffort != "" && !requestoverride.SupportsReasoningEffort(family, reasoningEffort) {
		return &ValidationError{Message: "思考级别覆盖无效"}
	}
	if serviceTier != "" {
		credentials["service_tier_override"] = serviceTier
	}
	if reasoningEffort != "" {
		credentials["reasoning_effort_override"] = reasoningEffort
	}
	return nil
}

func optionalCredentialToken(value optionalValue, label string) (string, error) {
	if !value.present || value.value == nil {
		return "", nil
	}
	text, ok := value.value.(string)
	if !ok || text == "" {
		if !ok {
			return "", &ValidationError{Message: label + "无效"}
		}
		return "", nil
	}
	// 形状单一真源 requestoverride.IsToken（首尾空白非法、长度上限 64）。
	if !requestoverride.IsToken(text) {
		return "", &ValidationError{Message: label + "无效"}
	}
	return text, nil
}

func requiredCredentialTextInput(value any, label string, maxBytes int) (string, error) {
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return "", &ValidationError{Message: label + "不能为空"}
	}
	trimmed := strings.TrimSpace(text)
	if err := assertCredentialTextByteLength(trimmed, label, maxBytes); err != nil {
		return "", err
	}
	return trimmed, nil
}

func optionalCredentialText(value optionalValue, label string, maxBytes int) (string, error) {
	if !value.present {
		return "", nil
	}
	text, ok := value.value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return "", &ValidationError{Message: label + "不能为空"}
	}
	trimmed := strings.TrimSpace(text)
	if err := assertCredentialTextByteLength(trimmed, label, maxBytes); err != nil {
		return "", err
	}
	return trimmed, nil
}

func optionalCredentialDateTime(value optionalValue, label string) (string, error) {
	if !value.present {
		return "", nil
	}
	// Node optionalServerDateTimeIso: any present value that fails to
	// canonicalize (null, non-string, malformed) throws.
	text, _ := value.value.(string)
	if strings.TrimSpace(text) == "" {
		return "", &ValidationError{Message: label + "必须是有效时间字符串"}
	}
	canonical, valid := canonicalRFC3339(text)
	if !valid {
		return "", &ValidationError{Message: label + "必须是有效时间字符串"}
	}
	return canonical, nil
}

func copyOptionalCredentialText(input map[string]any, output Credentials, key, label string, maxBytes int) error {
	value, err := optionalCredentialText(credentialField(input, key), label, maxBytes)
	if err != nil {
		return err
	}
	if value != "" {
		output[key] = value
	}
	return nil
}

func copyOptionalCredentialNonNegativeInteger(input map[string]any, output Credentials, key, label string) error {
	raw, present := input[key]
	if !present || raw == nil || raw == "" {
		return nil
	}
	if number, ok := raw.(float64); ok && number == float64(int64(number)) && number >= 0 {
		output[key] = number
		return nil
	}
	if text, ok := raw.(string); ok && isAllDigits(strings.TrimSpace(text)) {
		output[key] = strings.TrimSpace(text)
		return nil
	}
	return &ValidationError{Message: label + "必须是非负整数"}
}

func assertCredentialTextByteLength(value, label string, maxBytes int) error {
	// len() is the UTF-8 byte length, matching Buffer.byteLength(value, 'utf8').
	if len(value) > maxBytes {
		return &ValidationError{Message: fmt.Sprintf("%s不能超过 %d 字节", label, maxBytes)}
	}
	return nil
}

func assertAccountCredentialsJSONSize(credentials Credentials) error {
	encoded, err := json.Marshal(map[string]any(credentials))
	if err != nil {
		return err
	}
	if len(encoded) > accountCredentialsJSONMaxBytes {
		return &ValidationError{Message: fmt.Sprintf("账户凭据整体大小不能超过 %d 字节", accountCredentialsJSONMaxBytes)}
	}
	return nil
}

func assertKnownInputKeys(input map[string]any, allowedKeys map[string]bool, label string) error {
	unknownKeys := []string{}
	for key := range input {
		if !allowedKeys[key] {
			unknownKeys = append(unknownKeys, key)
		}
	}
	if len(unknownKeys) == 0 {
		return nil
	}
	sortStrings(unknownKeys)
	return &ValidationError{Message: label + "包含不支持的字段：" + strings.Join(unknownKeys, ", ")}
}

// canonicalizeNormalizedCredentials JSON-round-trips the normalized record so
// every value carries the decoded-JSON shape (float64 numbers, []any lists,
// map[string]any objects) — the same shape a Node decryptJson produces for the
// deep-equal change detection.
func canonicalizeNormalizedCredentials(credentials Credentials) (Credentials, error) {
	encoded, err := json.Marshal(map[string]any(credentials))
	if err != nil {
		return nil, err
	}
	decoded := Credentials{}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return nil, err
	}
	return decoded, nil
}

// credentialsDeepEqual mirrors Node isDeepStrictEqual over decoded-JSON
// records: canonicalize both sides to JSON text with sorted keys.
func credentialsDeepEqual(left, right Credentials) bool {
	if (left == nil) != (right == nil) {
		// Node compares {} and undefined as different when a credentials
		// record existed vs not; the sealed column never stores null, so the
		// nil side renders as an empty record.
		return len(left) == 0 && len(right) == 0
	}
	leftEncoded, err := json.Marshal(canonicalizeJSONValue(map[string]any(left)))
	if err != nil {
		return false
	}
	rightEncoded, err := json.Marshal(canonicalizeJSONValue(map[string]any(right)))
	if err != nil {
		return false
	}
	return string(leftEncoded) == string(rightEncoded)
}

// canonicalizeJSONValue 阶段 C 下沉 accountscore（批量域深比较与凭据归一化
// 共用），根包保留同名转发.
func canonicalizeJSONValue(value any) any {
	return accountscore.CanonicalizeJSONValue(value)
}
