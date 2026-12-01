package manualtest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountprobe"
	"github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
)

// DraftSnapshot 对齐 Node AccountTestDraftSnapshot 的 worker 消费字段投影
// （storage/account-test-tasks.repository.ts 的 v1 信封解密产物）。
type DraftSnapshot struct {
	ID                        string `json:"id"`
	StateTargetAccountID      string `json:"stateTargetAccountId,omitempty"`
	OwnerSystemAccountID      string `json:"ownerSystemAccountId"`
	GroupID                   string `json:"groupId"`
	GroupName                 string `json:"groupName,omitempty"`
	ProviderCode              string `json:"providerCode"`
	ProviderProtocolProfileID string `json:"providerProtocolProfileId,omitempty"`
	ConnectionPresetCode      string `json:"connectionPresetCode,omitempty"`
	ProtocolCode              string `json:"protocolCode,omitempty"`
	ProtocolVersion           string `json:"protocolVersion,omitempty"`
	Name                      string `json:"name"`
	// ProxyProfileID 是表单草稿绑定的代理档案：执行侧解析为出站 ProxyURL，
	// 缺失时海外上游直连不可达（历史卡死根因）。
	ProxyProfileID          string                      `json:"proxyProfileId,omitempty"`
	Credentials             map[string]any              `json:"credentials"`
	ClientCompatibility     string                      `json:"clientCompatibility"`
	SupportedModels         []string                    `json:"supportedModels,omitempty"`
	HealthCheckModel        string                      `json:"healthCheckModel"`
	HealthCheckEndpointMode string                      `json:"healthCheckEndpointMode"`
	ModelMappings           []accountprobe.ModelMapping `json:"modelMappings,omitempty"`
}

// DecryptDraft 等价 Node accountTestDraftSnapshot：v1 信封解密 + 规范化；
// 解密失败或形状不合法返回 (nil, nil)（Node catch → undefined → 任务回退
// 保存账户测试路径）。
func DecryptDraft(secret string, envelope string) (*DraftSnapshot, error) {
	var parsed any
	if err := accountcrypto.DecryptJSON(secret, envelope, &parsed); err != nil {
		return nil, err
	}
	return normalizeDraftSnapshot(parsed), nil
}

// isValidDraftClientCompatibility 对齐 Node accountClientCompatibility
// （account-test-tasks.repository.ts:1672-1675）：openai_standard |
// codex_responses 之外一律作废。
func isValidDraftClientCompatibility(value string) bool {
	return value == "openai_standard" || value == "codex_responses"
}

// isValidDraftHealthCheckEndpointMode 对齐 Node
// accountHealthCheckEndpointModeValue / ACCOUNT_HEALTH_CHECK_ENDPOINT_MODES
// （account-test-tasks.repository.ts:1774-1779、
// domain/account-health-check-endpoint-mode.ts）。
func isValidDraftHealthCheckEndpointMode(value string) bool {
	switch value {
	case "images_json",
		"chat_json", "chat_sse",
		"responses_json", "responses_sse",
		"messages_json", "messages_sse",
		"message_token_counting",
		"generate_content_json", "generate_content_sse",
		"interactions_json", "interactions_sse",
		"count_tokens", "embed_content", "embeddings_json", "rerank_json",
		"audio_speech", "audio_transcription_json",
		"video_create", "video_get", "video_content", "video_cancel",
		"audio_job_create", "audio_job_get", "audio_job_content", "audio_job_cancel",
		"realtime_session":
		return true
	case "":
		// 连接测试草稿不需要检查形态；空值由执行侧按注册表规格选择。
		return true
	}
	return false
}

// normalizeDraftSnapshot 对齐 normalizeAccountTestDraftSnapshot：必填字段缺失、
// credentials 非对象，或 clientCompatibility / healthCheckEndpointMode 不在
// Node 枚举内（accountClientCompatibility /
// accountHealthCheckEndpointModeValue 归一为 undefined）返回 nil——整份草稿
// 作废，任务回退保存账户测试路径（D3：worker 侧信封枚举校验）。
func normalizeDraftSnapshot(value any) *DraftSnapshot {
	record, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	text := func(key string) string {
		if raw, exists := record[key]; exists {
			if decoded, isText := raw.(string); isText {
				return strings.TrimSpace(decoded)
			}
		}
		return ""
	}
	draft := &DraftSnapshot{
		ID:                        text("id"),
		StateTargetAccountID:      text("stateTargetAccountId"),
		OwnerSystemAccountID:      text("ownerSystemAccountId"),
		GroupID:                   text("groupId"),
		GroupName:                 text("groupName"),
		ProviderCode:              text("providerCode"),
		ProviderProtocolProfileID: text("providerProtocolProfileId"),
		ConnectionPresetCode:      text("connectionPresetCode"),
		ProtocolCode:              text("protocolCode"),
		ProtocolVersion:           text("protocolVersion"),
		Name:                      text("name"),
		ProxyProfileID:            text("proxyProfileId"),
		ClientCompatibility:       text("clientCompatibility"),
		SupportedModels:           stringListValue(record["supportedModels"]),
		HealthCheckModel:          text("healthCheckModel"),
		HealthCheckEndpointMode:   text("healthCheckEndpointMode"),
		ModelMappings:             modelMappingsValue(record["modelMappings"]),
	}
	if credentials, ok := record["credentials"].(map[string]any); ok {
		draft.Credentials = credentials
	}
	if draft.ID == "" || draft.OwnerSystemAccountID == "" || draft.GroupID == "" ||
		draft.ProviderCode == "" || draft.Name == "" ||
		draft.Credentials == nil {
		return nil
	}
	// 连接测试草稿不要求检查模型；模型测试草稿保持原必填契约。
	modes := draftCredentialEndpointModes(draft.Credentials)
	if draft.HealthCheckModel == "" {
		if capabilitydomain.TestKindForEndpointModes(modes) == capabilitydomain.TestKindModel {
			return nil
		}
		if len(draft.SupportedModels) > 0 {
			draft.HealthCheckModel = strings.TrimSpace(draft.SupportedModels[0])
		}
	}
	if !isValidDraftClientCompatibility(draft.ClientCompatibility) ||
		!isValidDraftHealthCheckEndpointMode(draft.HealthCheckEndpointMode) {
		return nil
	}
	return draft
}

// draftCredentialEndpointModes 读取草稿凭据声明的 endpoint modes。
func draftCredentialEndpointModes(credentials map[string]any) []string {
	raw, ok := credentials["supported_endpoint_modes"]
	if !ok {
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if text, ok := item.(string); ok {
			out = append(out, strings.TrimSpace(text))
		}
	}
	return out
}

// modelMappingsValue 解析网关保存到草稿信封中的 modelMappings。草稿快照
// 可能来自旧版本（字段缺失），也可能包含显式 enabled=false 的行；后者
// 必须和保存账户查询一样被忽略，不能让手动测试误用已停用映射。
// v27（自定义模型与模型映射设计 §6）起网关信封写 targetSupportedModel /
// targetEndpointFamily，旧 hybrid 快照写 upstreamModel / upstreamEndpointFamily；
// 这里同时兼容两种形状，目标名与目标协议族取 v27 键优先。
func modelMappingsValue(value any) []accountprobe.ModelMapping {
	items, ok := value.([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	mappings := make([]accountprobe.ModelMapping, 0, len(items))
	for _, item := range items {
		record, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if enabled, present := record["enabled"]; present {
			if flag, isBool := enabled.(bool); isBool && !flag {
				continue
			}
		}
		text := func(key string) string {
			value, ok := record[key].(string)
			if !ok {
				return ""
			}
			return strings.TrimSpace(value)
		}
		sourceMode := text("sourceMatchMode")
		if sourceMode == "" {
			sourceMode = accountprobe.MappingMatchModeExact
		}
		upstreamModel := text("targetSupportedModel")
		if upstreamModel == "" {
			upstreamModel = text("upstreamModel")
		}
		upstreamFamily := text("targetEndpointFamily")
		if upstreamFamily == "" {
			upstreamFamily = text("upstreamEndpointFamily")
		}
		targetMode := text("targetMatchMode")
		if targetMode == "" {
			if strings.HasSuffix(upstreamModel, "*") {
				targetMode = accountprobe.MappingMatchModePrefix
			} else {
				targetMode = accountprobe.MappingMatchModeExact
			}
		}
		mapping := accountprobe.ModelMapping{
			SourceModel:            text("sourceModel"),
			SourceMatchMode:        sourceMode,
			SourceEndpointFamily:   text("sourceEndpointFamily"),
			UpstreamModel:          upstreamModel,
			UpstreamEndpointFamily: upstreamFamily,
			TargetMatchMode:        targetMode,
		}
		if mapping.SourceModel == "" || mapping.SourceEndpointFamily == "" ||
			mapping.UpstreamModel == "" || mapping.UpstreamEndpointFamily == "" {
			continue
		}
		mappings = append(mappings, mapping)
	}
	if len(mappings) == 0 {
		return nil
	}
	return mappings
}

func stringListValue(value any) []string {
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	models := make([]string, 0, len(list))
	for _, item := range list {
		text, ok := item.(string)
		if !ok {
			continue
		}
		normalized := strings.TrimSpace(text)
		if normalized == "" {
			continue
		}
		models = append(models, normalized)
	}
	if len(models) == 0 {
		return nil
	}
	return models
}

// isGatewaySupportedDraftProtocol 对齐 isGatewaySupportedProtocolProfile 的
// 协议/版本谓词（openai+v1 | anthropic+v1 | gemini+v1beta）。
func isGatewaySupportedDraftProtocol(protocolCode, protocolVersion string) bool {
	switch normalizeToken(protocolCode) {
	case "openai":
		return normalizeToken(protocolVersion) == "v1"
	case "anthropic":
		return normalizeToken(protocolVersion) == "v1"
	case "gemini":
		return normalizeToken(protocolVersion) == "v1beta"
	default:
		return false
	}
}

func normalizeToken(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

// apiKeyEntries 等价 Node accountApiKeyEntries（api_keys 池优先，回落单
// api_key；去空白去重，index 保留原始下标）。指纹 = HMAC-SHA256(secret, key)。
func apiKeyEntries(secret string, credentials map[string]any) []accountprobe.KeyEntry {
	var rawKeys []any
	if list, ok := credentials["api_keys"].([]any); ok && len(list) > 0 {
		rawKeys = list
	} else {
		rawKeys = []any{credentials["api_key"]}
	}
	entries := make([]accountprobe.KeyEntry, 0, len(rawKeys))
	seen := map[string]bool{}
	for index, value := range rawKeys {
		text, ok := value.(string)
		if !ok {
			continue
		}
		key := strings.TrimSpace(text)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		entries = append(entries, accountprobe.KeyEntry{
			Key:         key,
			Fingerprint: fingerprintAPIKey(secret, key),
			Index:       index,
		})
	}
	return entries
}

func fingerprintAPIKey(secret, key string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(key))
	return hex.EncodeToString(mac.Sum(nil))
}

// selectedAPIKeyForDraft 等价 openAIDraftAccountSecret 的 API Key 默认凭据
// 分支（OAuth 账户形态已退场）：Key 池条目优先，否则凭据 api_key。
func selectedAPIKeyForDraft(draft *DraftSnapshot, entries []accountprobe.KeyEntry) string {
	if len(entries) > 0 {
		return entries[0].Key
	}
	return credentialText(draft.Credentials, "api_key")
}

func credentialText(credentials map[string]any, key string) string {
	if credentials == nil {
		return ""
	}
	if value, ok := credentials[key].(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

// draftBaseURL 等价 openAIDraftAccountSecret 的 base_url 分支
// （stringCredential(credentials.base_url) || 'https://api.openai.com/v1'）。
func draftBaseURL(credentials map[string]any) string {
	if base := credentialText(credentials, "base_url"); base != "" {
		return base
	}
	return "https://api.openai.com/v1"
}

// firstExactDraftSupportedModel 取草稿支持项中首个具体名：prefix 项是末尾
// 单星匹配模式，不是可发给上游的模型名。新快照由网关在连接测试缺检查模型时
// 已派生 exact 锚点；此回退兼容旧快照，避免把 `foo-*` 当作探测模型。
func firstExactDraftSupportedModel(names []string) string {
	for _, name := range names {
		text := strings.TrimSpace(name)
		if text != "" && !strings.Contains(text, "*") {
			return text
		}
	}
	return ""
}

// draftView 由解密草稿组装探针视图（manualtest executor 消费）。
func draftView(secret string, draft *DraftSnapshot, modelOverride, endpointModeOverride string) *accountprobe.View {
	entries := apiKeyEntries(secret, draft.Credentials)
	healthModel := draft.HealthCheckModel
	// BUG-0255（与 executor.go 保存账户路径同语义）：编辑弹窗草稿测试允许
	// 选中供应商目录内、但不在草稿 SupportedModels 里的模型（§5.1 自由选模
	// 型）；只覆写 HealthCheckModel 会落回 resolveTestModel 对 SupportedModels
	// 的成员校验而拒绝。钉住 ProbeModelOverride 走显式分支跳过该校验，
	// HealthCheckModel 同步覆写保持结果信封展示本次模型。
	probeModelOverride := ""
	if strings.TrimSpace(modelOverride) != "" {
		healthModel = strings.TrimSpace(modelOverride)
		probeModelOverride = healthModel
	}
	healthMode := draft.HealthCheckEndpointMode
	if strings.TrimSpace(endpointModeOverride) != "" {
		healthMode = strings.TrimSpace(endpointModeOverride)
	}
	if strings.TrimSpace(healthModel) == "" {
		healthModel = firstExactDraftSupportedModel(draft.SupportedModels)
	}
	return &accountprobe.View{
		AccountID:                 draft.ID,
		AccountName:               draft.Name,
		Status:                    "active",
		ProviderCode:              draft.ProviderCode,
		ProtocolCode:              draft.ProtocolCode,
		ProtocolVersion:           draft.ProtocolVersion,
		ProviderProtocolProfileID: draft.ProviderProtocolProfileID,
		ConnectionPresetCode:      draft.ConnectionPresetCode,
		ClientCompatibility:       draft.ClientCompatibility,
		HealthCheckModel:          healthModel,
		HealthCheckEndpointMode:   healthMode,
		ProbeModelOverride:        probeModelOverride,
		SupportedModels:           draft.SupportedModels,
		ModelMappings:             draft.ModelMappings,
		BaseURL:                   draftBaseURL(draft.Credentials),
		Credentials:               draft.Credentials,
		APIKeyEntries:             entries,
		SelectedAPIKey:            selectedAPIKeyForDraft(draft, entries),
		NormalizeEndpointModes:    normalizeDraftEndpointModes(draft),
	}
}

// normalizeDraftEndpointModes 等价 supportedEndpointModesFromCredentials 的
// worker 侧窄投影（credentials.supported_endpoint_modes 有效值过滤）。
// gateway 写入草稿时已按协议归一化；缺失时由 accountprobe 的
// manualTestEndpointModes 以空集合回落请求形态解析（无可用形态报配置错误）。
func normalizeDraftEndpointModes(draft *DraftSnapshot) map[accountprobe.EndpointMode]bool {
	modes := map[accountprobe.EndpointMode]bool{}
	list, ok := draft.Credentials["supported_endpoint_modes"].([]any)
	if !ok {
		return modes
	}
	for _, item := range list {
		text, isText := item.(string)
		if !isText {
			continue
		}
		switch accountprobe.EndpointMode(text) {
		case accountprobe.ModeChatJSON, accountprobe.ModeChatSSE,
			accountprobe.ModeResponsesJSON, accountprobe.ModeResponsesSSE,
			accountprobe.ModeMessagesJSON, accountprobe.ModeMessagesSSE,
			accountprobe.ModeMessageTokenCounting,
			accountprobe.ModeGenerateContentJSON, accountprobe.ModeGenerateContentSSE,
			accountprobe.ModeInteractionsJSON, accountprobe.ModeInteractionsSSE,
			accountprobe.ModeCountTokens, accountprobe.ModeEmbedContent,
			accountprobe.ModeEmbeddingsJSON, accountprobe.ModeRerankJSON,
			accountprobe.ModeImagesJSON,
			accountprobe.ModeVideoCreate, accountprobe.ModeVideoGet,
			accountprobe.ModeVideoContent, accountprobe.ModeVideoCancel,
			accountprobe.ModeAudioSpeech, accountprobe.ModeAudioTranscriptionJSON,
			accountprobe.ModeAudioJobCreate, accountprobe.ModeAudioJobGet,
			accountprobe.ModeAudioJobContent, accountprobe.ModeAudioJobCancel,
			accountprobe.ModeRealtimeSession:
			modes[accountprobe.EndpointMode(text)] = true
		}
	}
	return modes
}

// marshalJSONEnvelope 序列化结果信封（Node JSON.stringify 等价）。
func marshalJSONEnvelope(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}
