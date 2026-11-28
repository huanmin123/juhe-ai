// connector_options.go —— 连接器投影数据：displayName、credentialFields、
// OAuth 托管端点与 vendor × domain 默认 exact 具体名的编译期唯一事实源
// （自定义模型与模型映射设计 §11.1/§12、投影接口固定契约 §304 与
// 接口契约与权限矩阵 `GET /__aisys__/api/accounts/connector-options` 目标载荷）。
//
// 数据来源与归域规则（设计 §11.1：registry 数据补齐是 P0/P2 的前置）：
//   - displayName：vendor/preset/账户类型显示标签的组合，vendor 标签与
//     maintenance seed 的 vendors 行 Name 同源（pg_schema.go pgSeedProviders）；
//   - credentialFields：键/标签/输入类型/必填/敏感，取值依据 gateway 写侧
//     凭据校验器（accounts/credentials_normalize.go 的 api_key/oauth/
//     google_oauth 三臂 allowlist 与必填规则）与既有前端表单字段
//     （accountCredentials.ts），不在投影层发明键名；
//   - OAuth 托管端点（authorizationUrl/refreshUrl/oauthType）：从
//     gateway oauthmgmt 四家 OAuth 常量迁入 registry 作为唯一真源（设计
//     §11.1「OAuth 端点从 oauthmgmt 常量迁入 registry」）；oauthmgmt 自身
//     改读 registry 归后续批次，本文件迁入后不得在第二处复制端点字面量；
//   - vendor × domain 默认具体名（DefaultSupportedModels，每项
//     {model, matchMode}，目标态只用 exact）：把 vendor 级
//     default_supported_models_json（maintenance pgSeedProviders，跨域混装
//     清单）按该 vendor 内置目录行（model_catalog_data_gen.go 的 Mode /
//     SupportedAPIProtocolsJSON / 媒体定价列）归入 chat/video/audio/image/
//     embedding/rerank 六域，不把混装清单原样塞进每个域。每个名字都已核对
//     目录行存在且运行时可见（active + catalog_visible + shutdown 未到，
//     链路证据：maintenance provider_defaults_catalog_invariant_test.go 锁定
//     「vendor 默认清单 ⊆ 可见目录」+ 本包测试锁定「矩阵 ⊆ vendor 默认清单」）。
//
// no_default 判定（设计 §304：每个允许的 (preset, domain) 组合必须至少一项，
// 或显式 no_default；不得为空数组含糊放行）：
//   - vendor 默认清单无某域条目时该域显式 no_default（带判定依据），不从
//     内置目录另补默认名——默认清单以运营清单为准，禁止把目录行批量兜底成
//     默认（避免把「目录有」误当「运营默认」）；
//   - 不得 invent 目录外模型名；保持大小写与原始名字。
//
// 投影语义：
//   - 连接器 = 可选连接档案（preset）+ 账户类型/OAuth 维度；同一 vendor 的
//     API Key/OAuth 行不可混淆。connectorId 固定为
//     `<driver>.<accountType>.[<oauthType>.]<preset>`（gemini google_oauth
//     三种 oauth type 各成一个连接器，与 §1.1 注册表行一一对应）。
//   - 身份字段一等投影：vendorCode/accountType/oauthType/protocolSurfaceCode
//     直接来自 registry 行，前端构造创建载荷时不得从 connectorId 反解；
//     protocolSurfaceCode 对纯媒体 preset 为 JSON null。
//   - protocolProfileId 投影 preset code：registry 的连接预设即协议档案
//     （绑定协议面与 operation templates）。目标创建载荷使用
//     connectionPresetCode，历史 `profile_*` 命名空间已退役，不作为投影取值。
//   - chat 域 endpointModeCombos 复用 AllowedEndpointModeCombos（60 条 chat
//     域单 mode 组合）按连接器过滤；五域（image/audio/video/embedding/
//     rerank）显式空数组（不展开 mode，五域退役设计 §3）。
//   - 本文件新增数据不进入 RegistryFingerprint：既有 canonical JSON 元素
//     字段与算法（§1.1 :56）零改动，60 条 chat 单 mode 元素集合不变。
package contracts

import "strings"

// ConnectorModelMatchModeExact 是 vendor × domain 默认支持项的目标态
// matchMode（自定义模型与模型映射设计 §5.1/§304：目标态默认只用 exact）。
const ConnectorModelMatchModeExact = "exact"

// 凭据字段输入类型（设计 §304：输入类型；password 表示敏感输入渲染，
// select 表示取值受 options 约束的枚举选择）。
const (
	ConnectorCredentialInputText     = "text"
	ConnectorCredentialInputPassword = "password"
	ConnectorCredentialInputSelect   = "select"
)

// ---------------------------------------------------------------------------
// 投影载荷类型（§304 固定字段，JSON 键名即接口契约）
// ---------------------------------------------------------------------------

// ConnectorCredentialCondition 是凭据字段的条件必填规则（§304 扩展）：
// Field 引用表单上下文键（当前仅 oauthType / oauthMode），Values 任一命中即该
// 条件成立。一条字段的 RequiredWhen 内多个条件之间是 AND：全部成立才必填。
// 规则只描述表单可观察条件，最终仍由写侧校验兜底。
type ConnectorCredentialCondition struct {
	Field  string   `json:"field"`
	Values []string `json:"values"`
}

// ConnectorCredentialOption 是枚举型凭据字段的合法取值（value 为落库规范化
// 值，label 为展示文案）。仅 options 非空时字段是封闭枚举，写侧不接受的自由
// 文本不得进入投影。
type ConnectorCredentialOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// ConnectorCredentialField 是连接器凭据字段的投影元数据（键、标签、输入
// 类型、必填、敏感，以及条件必填与枚举取值）。只描述字段形状，不携带任何
// 凭据值。
type ConnectorCredentialField struct {
	Key          string                         `json:"key"`
	Label        string                         `json:"label"`
	InputType    string                         `json:"inputType"`
	Required     bool                           `json:"required"`
	Sensitive    bool                           `json:"sensitive"`
	RequiredWhen []ConnectorCredentialCondition `json:"requiredWhen,omitempty"`
	Options      []ConnectorCredentialOption    `json:"options,omitempty"`
	DefaultValue string                         `json:"defaultValue,omitempty"`
}

// ConnectorOAuthInfo 是 OAuth 连接器的托管端点投影（授权/刷新端点与
// oauthType）。API Key 连接器整体投影为 JSON null。OAuthType 是注册表
// oauth_type 列的忠实投影：google_oauth 行携带三值之一（code_assist/
// google_one/ai_studio），gpt/xai/anthropic 的 oauth 行在注册表中为
// SQL NULL，投影为空串。
type ConnectorOAuthInfo struct {
	AuthorizationURL string `json:"authorizationUrl"`
	RefreshURL       string `json:"refreshUrl"`
	OAuthType        string `json:"oauthType"`
}

// ConnectorOAuthEndpoints 返回 driver 的托管 OAuth 授权/刷新端点（registry
// 唯一真源）。oauthmgmt 与 jobs oauthrefresh 的端点常量由此派生，禁止各自
// 保留第二份字面量。未知 driver 返回 false。
func ConnectorOAuthEndpoints(driver string) (ConnectorOAuthInfo, bool) {
	info, ok := connectorOAuthEndpointRows[strings.TrimSpace(driver)]
	return info, ok
}

// DefaultProtocolProfileForVendor 返回 vendor 的新建默认连接 preset（registry
// 唯一真源）；未知 vendor 返回空串。草稿/测试链省略 preset 时必须与本函数
// 一致，不得另维护 vendor switch。
func DefaultProtocolProfileForVendor(vendor string) string {
	return connectorDefaultPresetByVendor[strings.ToLower(strings.TrimSpace(vendor))]
}

// ConnectorDefaultModel 是 vendor × domain 的默认支持项。
type ConnectorDefaultModel struct {
	Model     string `json:"model"`
	MatchMode string `json:"matchMode"`
}

// ConnectorDefaultExactModelNames 返回 vendor × domain 默认矩阵中
// match_mode=exact 的具体名（保持 registry 顺序）。第二个返回值 hasDefault
// 表示该组合在矩阵中显式声明了默认具体名：false = no_default（或默认项无
// exact）。调用方（OAuth 托管建户、导入 v2 省略回填、公开 API/检查模型缺省
// 派生）按自定义模型与模型映射设计 §11.5 以账户级失败/重派生失败处理，不得
// 再回落任何 vendor 级清单或目录兜底。未知 vendor/domain 同样返回 false
// （矩阵完整性由包初始化守护，运行期不 panic）。
func ConnectorDefaultExactModelNames(vendorCode, domain string) ([]string, bool) {
	defaults := connectorDomainDefaultsFor(vendorCode, domain)
	if defaults.NoDefault {
		return nil, false
	}
	names := make([]string, 0, len(defaults.Models))
	for _, model := range defaults.Models {
		if model.MatchMode == ConnectorModelMatchModeExact {
			names = append(names, model.Model)
		}
	}
	if len(names) == 0 {
		return nil, false
	}
	return names, true
}

// ConnectorOption 是 connector-options 只读投影的单项（设计 §304：不返回
// 任何凭据值或内部注册表对象）。除设计最初列出的十字段外，P2a 复审补入
// 创建载荷所需的身份一等字段（vendorCode/accountType/oauthType/
// protocolSurfaceCode）：前端不得从 connectorId 反解或硬编码九家连接器；
// 这些字段都是注册表既有事实的忠实投影，不引入第二份清单。
type ConnectorOption struct {
	ConnectorID string   `json:"connectorId"`
	DisplayName string   `json:"displayName"`
	Domains     []string `json:"domains"`
	VendorCode  string   `json:"vendorCode"`
	DriverCode  string   `json:"driverCode"`
	AccountType string   `json:"accountType"`
	OAuthType   string   `json:"oauthType"` // api_key 行与注册表 oauth_type=NULL 行为空串
	// ProtocolProfileID 是 registry 连接预设 code（14 值），即目标架构的
	// 协议档案身份；不是历史 provider_protocol_profiles 的 profile_* 命名空间。
	ProtocolProfileID string `json:"protocolProfileId"`
	// ProviderProtocolProfileID 是 preset 唯一对应的历史 profile_* 档案 id
	// （registry ProfileID 投影）。管理面表单仍以该 id 作为档案身份，读面与
	// 投影共用同一 registry 映射，前端不得再维护 profile↔preset 对照表。
	ProviderProtocolProfileID string `json:"providerProtocolProfileId"`
	// DefaultProtocolProfile 标记该连接器所属 preset 是其 vendor 的新建默认
	// 协议档案（`connectorDefaultPresetByVendor`）。同一 vendor 下所有连接器
	// 里恰有一个 preset 的全行带该标记；前端据此选定创建表单的初始档案，
	// 不再按 preset 字典序或本地清单猜测。
	DefaultProtocolProfile bool `json:"defaultProtocolProfile"`
	// ProtocolSurfaceCode 是连接的 protocol_surface_code（纯媒体 preset 为 null）。
	ProtocolSurfaceCode    *string                    `json:"protocolSurfaceCode"`
	CredentialFields       []ConnectorCredentialField `json:"credentialFields"`
	DefaultBaseURL         string                     `json:"defaultBaseUrl"`
	OAuth                  *ConnectorOAuthInfo        `json:"oauth"`
	DefaultSupportedModels []ConnectorDefaultModel    `json:"defaultSupportedModels"`
	EndpointModeCombos     []string                   `json:"endpointModeCombos"`
}

// ---------------------------------------------------------------------------
// 显示标签（vendor 标签与 maintenance seed vendors 行 Name 同源）
// ---------------------------------------------------------------------------

var connectorVendorDisplayNames = map[string]string{
	VendorGPT:        "GPT",
	VendorXAI:        "xAI / Grok",
	VendorDeepSeek:   "DeepSeek",
	VendorAnthropic:  "Anthropic",
	VendorGemini:     "Gemini",
	VendorGLM:        "智谱 GLM",
	VendorMiniMax:    "MiniMax",
	VendorVolcengine: "火山方舟",
	VendorQwen:       "通义百炼",
}

// connectorDefaultPresetByVendor 是每个 vendor 的新建默认协议档案（preset）。
// 这是运营事实的 registry 投影（与 displayName/凭据字段同层），不是前端清单
// 的第二份副本：创建表单按投影的 DefaultProtocolProfile 标记选初始档案，禁止
// 前端按 preset 字典序猜（DeepSeek/GLM 的 Anthropic 档会排在 OpenAI 档之前，
// 字典序会把默认档案错指到 Anthropic 面）。每 vendor 恰一条；包初始化校验
// 该 preset 确实出现在此 vendor 的连接组合中，缺项/错项直接 panic。
var connectorDefaultPresetByVendor = map[string]string{
	VendorGPT:        PresetGPTOpenAIV1,
	VendorXAI:        PresetXAIOpenAIV1,
	VendorDeepSeek:   PresetDeepSeekOpenAIV1,
	VendorAnthropic:  PresetAnthropicV1,
	VendorGemini:     PresetGeminiNativeV1Beta,
	VendorGLM:        PresetGLMCodingOpenAIV1,
	VendorMiniMax:    PresetMiniMaxMedia,
	VendorVolcengine: PresetVolcengineArk,
	VendorQwen:       PresetQwenDashScope,
}

// validateConnectorDefaultPresets 在包初始化时校验默认档案表：每个存在连接
// 组合的 vendor 都必须登记默认 preset，且该 preset 必须属于该 vendor（跨
// vendor 误配会让创建表单落到别的驱动器），表里也不得出现无连接器的 vendor。
func validateConnectorDefaultPresets() {
	connectorVendors := map[string]bool{}
	for _, combo := range connectorCombos {
		driver, ok := connectorDriverRecordIndex[combo.Driver]
		if !ok {
			continue // buildConnectorOptionRecords 已对未注册 driver panic
		}
		connectorVendors[driver.Vendor] = true
	}
	for vendor := range connectorVendors {
		preset, ok := connectorDefaultPresetByVendor[vendor]
		if !ok {
			panic("connector registry: vendor " + vendor + " 未登记默认协议档案")
		}
		found := false
		for _, combo := range connectorCombos {
			if combo.Preset != preset {
				continue
			}
			if driver, ok := connectorDriverRecordIndex[combo.Driver]; ok && driver.Vendor == vendor {
				found = true
				break
			}
		}
		if !found {
			panic("connector registry: vendor " + vendor + " 的默认协议档案 " + preset + " 不属于该 vendor")
		}
	}
	for vendor := range connectorDefaultPresetByVendor {
		if !connectorVendors[vendor] {
			panic("connector registry: 默认协议档案表登记了无连接器的 vendor " + vendor)
		}
	}
}

// connectorPresetDisplayNames 是 14 个连接预设的显示标签（协议档案名）。
var connectorPresetDisplayNames = map[string]string{
	PresetGPTOpenAIV1:            "OpenAI v1",
	PresetXAIOpenAIV1:            "OpenAI v1",
	PresetDeepSeekOpenAIV1:       "OpenAI 兼容",
	PresetDeepSeekAnthropicV1:    "Anthropic Messages",
	PresetAnthropicV1:            "Anthropic Messages",
	PresetGeminiOpenAIChatV1Beta: "OpenAI 兼容 Chat",
	PresetGeminiNativeV1Beta:     "原生 v1beta",
	PresetGLMGeneralOpenAIV1:     "通用 OpenAI Chat",
	PresetGLMCodingOpenAIV1:      "Coding OpenAI Chat",
	PresetGLMCodingAnthropicV1:   "Coding Anthropic Messages",
	PresetMiniMaxMedia:           "媒体（视频 / 语音）",
	PresetVolcengineArk:          "方舟 Ark",
	PresetVolcengineOpenSpeech:   "语音 Openspeech",
	PresetQwenDashScope:          "DashScope",
}

var connectorAccountTypeDisplayNames = map[string]string{
	AccountTypeAPIKey:      "API Key",
	AccountTypeOAuth:       "OAuth",
	AccountTypeGoogleOAuth: "Google OAuth",
}

// ---------------------------------------------------------------------------
// OAuth 托管端点（oauthmgmt 四家 OAuth 常量迁入，registry 唯一真源）
// ---------------------------------------------------------------------------

// connectorOAuthEndpointRows 按 driver 登记托管 OAuth 的授权/刷新端点。
// refreshUrl 与 oauthmgmt 的 token 端点同值（四家的授权码交换与刷新共用
// 同一 token 端点）。gemini 三种 oauth type 共用 Google 端点，oauthType
// 随连接器行携带。
var connectorOAuthEndpointRows = map[string]ConnectorOAuthInfo{
	DriverGPT: {
		AuthorizationURL: "https://auth.openai.com/oauth/authorize",
		RefreshURL:       "https://auth.openai.com/oauth/token",
	},
	DriverXAI: {
		AuthorizationURL: "https://auth.x.ai/oauth2/authorize",
		RefreshURL:       "https://auth.x.ai/oauth2/token",
	},
	DriverAnthropic: {
		AuthorizationURL: "https://claude.ai/oauth/authorize",
		RefreshURL:       "https://platform.claude.com/v1/oauth/token",
	},
	DriverGemini: {
		AuthorizationURL: "https://accounts.google.com/o/oauth2/v2/auth",
		RefreshURL:       "https://oauth2.googleapis.com/token",
	},
}

// ---------------------------------------------------------------------------
// 凭据字段元数据（写侧 credentials_normalize.go 三臂的投影）
// ---------------------------------------------------------------------------

var (
	// connectorAPIKeyCredentialFields 是 api_key 连接器的通用凭据字段：
	// api_key 必填敏感（normalizeAPIKeyAccountCredentials 的必填键）。
	connectorAPIKeyCredentialFields = []ConnectorCredentialField{
		{Key: "api_key", Label: "API Key", InputType: ConnectorCredentialInputPassword, Required: true, Sensitive: true},
	}
	// connectorVolcengineSpeechCredentialFields 是 volcengine_openspeech 的
	// 单值语音凭据（契约 §9.2 / chainVolcengineSpeechCredentials）：speech_token
	// 是语音服务域 openspeech.bytedance.com 的 X-Api-Key 出站凭据，与 ark API
	// Key 相互独立；openspeech 连接只承接 audio 域，缺该键的账户无法派发，
	// 因此投影为必填。旧版语音应用双值 speech_appid 已随旧端点下线退役为可选
	// 遗留键，不进入投影，禁止新表单继续收集。
	connectorVolcengineSpeechCredentialFields = []ConnectorCredentialField{
		{Key: "speech_token", Label: "火山语音 Access Token", InputType: ConnectorCredentialInputPassword, Required: true, Sensitive: true},
	}
	// connectorOAuthCredentialFields / connectorAnthropicOAuthCredentialFields
	// 是 oauth 连接器的凭据字段。gpt/xai 的写侧规则是 access_token 与
	// refresh_token 至少其一（"OAuth 凭据不能为空"），单字段无独立必填，
	// Required 均为 false；anthropic 档案强制 access_token 必填（"Anthropic
	// OAuth Access Token 不能为空"）。gpt 的自定义 OAuth Client ID 是
	// refresh_token 模式的可选输入（留空用内置 Codex Client ID）；xai 无该
	// 输入。account_id 等元数据由托管 OAuth 流程写入，不作为用户输入字段。
	connectorOAuthCredentialFields = []ConnectorCredentialField{
		{Key: "access_token", Label: "Access Token", InputType: ConnectorCredentialInputPassword, Required: false, Sensitive: true},
		{Key: "refresh_token", Label: "Refresh Token", InputType: ConnectorCredentialInputPassword, Required: false, Sensitive: true},
	}
	connectorGPTOAuthCredentialFields = []ConnectorCredentialField{
		{Key: "access_token", Label: "Access Token", InputType: ConnectorCredentialInputPassword, Required: false, Sensitive: true},
		{Key: "refresh_token", Label: "Refresh Token", InputType: ConnectorCredentialInputPassword, Required: false, Sensitive: true},
		{Key: "client_id", Label: "Client ID", InputType: ConnectorCredentialInputText, Required: false, Sensitive: false},
	}
	connectorAnthropicOAuthCredentialFields = []ConnectorCredentialField{
		{Key: "access_token", Label: "Access Token", InputType: ConnectorCredentialInputPassword, Required: true, Sensitive: true},
		{Key: "refresh_token", Label: "Refresh Token", InputType: ConnectorCredentialInputPassword, Required: false, Sensitive: true},
	}
	// connectorGoogleOAuthCredentialFields 是 gemini google_oauth 的凭据字段：
	// access/refresh 至少其一；ai_studio 使用自带 OAuth client，Client ID/Secret
	// 在 manual/refresh_token 形态必填（直接 Access Token 不需要）；code_assist/
	// google_one 使用内置 client，不投影 Client ID/Secret；project_id 在直接
	// Token 形态必填（托管形态由后端探测）；tier_id 是 oauthType 对应的封闭枚举，
	// 以 select + options + defaultValue 投影。oauth_type 由连接器行固定，经
	// oauth.oauthType 投影，不是用户输入字段。
	connectorGoogleOAuthCodeAssistCredentialFields = []ConnectorCredentialField{
		{
			Key: "access_token", Label: "Access Token", InputType: ConnectorCredentialInputPassword, Sensitive: true,
			RequiredWhen: []ConnectorCredentialCondition{{Field: "oauthMode", Values: []string{"access_token"}}},
		},
		{Key: "refresh_token", Label: "Refresh Token", InputType: ConnectorCredentialInputPassword, Required: false, Sensitive: true},
		{
			Key: "project_id", Label: "GCP Project ID", InputType: ConnectorCredentialInputText, Sensitive: false,
			RequiredWhen: []ConnectorCredentialCondition{{Field: "oauthMode", Values: []string{"access_token"}}},
		},
		{Key: "quota_project_id", Label: "Quota Project ID", InputType: ConnectorCredentialInputText, Sensitive: false},
		{
			Key: "tier_id", Label: "额度层级", InputType: ConnectorCredentialInputSelect, Sensitive: false,
			Options: []ConnectorCredentialOption{
				{Value: "gcp_standard", Label: "GCP Standard"},
				{Value: "gcp_enterprise", Label: "GCP Enterprise"},
			},
			DefaultValue: "gcp_standard",
		},
	}
	connectorGoogleOAuthGoogleOneCredentialFields = []ConnectorCredentialField{
		{
			Key: "access_token", Label: "Access Token", InputType: ConnectorCredentialInputPassword, Sensitive: true,
			RequiredWhen: []ConnectorCredentialCondition{{Field: "oauthMode", Values: []string{"access_token"}}},
		},
		{Key: "refresh_token", Label: "Refresh Token", InputType: ConnectorCredentialInputPassword, Required: false, Sensitive: true},
		{
			Key: "project_id", Label: "GCP Project ID", InputType: ConnectorCredentialInputText, Sensitive: false,
			RequiredWhen: []ConnectorCredentialCondition{{Field: "oauthMode", Values: []string{"access_token"}}},
		},
		{Key: "quota_project_id", Label: "Quota Project ID", InputType: ConnectorCredentialInputText, Sensitive: false},
		{
			Key: "tier_id", Label: "额度层级", InputType: ConnectorCredentialInputSelect, Sensitive: false,
			Options: []ConnectorCredentialOption{
				{Value: "google_one_free", Label: "Google One Free"},
				{Value: "google_ai_pro", Label: "Google AI Pro"},
				{Value: "google_ai_ultra", Label: "Google AI Ultra"},
			},
			DefaultValue: "google_one_free",
		},
	}
	connectorGoogleOAuthAIStudioCredentialFields = []ConnectorCredentialField{
		{
			Key: "access_token", Label: "Access Token", InputType: ConnectorCredentialInputPassword, Sensitive: true,
			RequiredWhen: []ConnectorCredentialCondition{{Field: "oauthMode", Values: []string{"access_token"}}},
		},
		{Key: "refresh_token", Label: "Refresh Token", InputType: ConnectorCredentialInputPassword, Required: false, Sensitive: true},
		{
			Key: "client_id", Label: "Client ID", InputType: ConnectorCredentialInputText, Sensitive: false,
			RequiredWhen: []ConnectorCredentialCondition{{Field: "oauthMode", Values: []string{"manual", "refresh_token"}}},
		},
		{
			Key: "client_secret", Label: "Client Secret", InputType: ConnectorCredentialInputPassword, Sensitive: true,
			RequiredWhen: []ConnectorCredentialCondition{{Field: "oauthMode", Values: []string{"manual", "refresh_token"}}},
		},
		{Key: "project_id", Label: "GCP Project ID", InputType: ConnectorCredentialInputText, Sensitive: false},
		{Key: "quota_project_id", Label: "Quota Project ID", InputType: ConnectorCredentialInputText, Sensitive: false},
		{
			Key: "tier_id", Label: "额度层级", InputType: ConnectorCredentialInputSelect, Sensitive: false,
			Options: []ConnectorCredentialOption{
				{Value: "aistudio_free", Label: "AI Studio Free"},
				{Value: "aistudio_paid", Label: "AI Studio Paid"},
			},
			DefaultValue: "aistudio_free",
		},
	}
)

// connectorGoogleOAuthCredentialFieldsFor 返回 google_oauth 指定 oauthType 的
// 字段清单。三种 oauthType 的凭据形态不同（内置 client / 自带 client / 项目
// 必填），不能共用一份“最大集”让前端自行过滤。
func connectorGoogleOAuthCredentialFieldsFor(oauthType string) []ConnectorCredentialField {
	switch oauthType {
	case "google_one":
		return append([]ConnectorCredentialField(nil), connectorGoogleOAuthGoogleOneCredentialFields...)
	case "ai_studio":
		return append([]ConnectorCredentialField(nil), connectorGoogleOAuthAIStudioCredentialFields...)
	default:
		return append([]ConnectorCredentialField(nil), connectorGoogleOAuthCodeAssistCredentialFields...)
	}
}

// connectorCredentialFieldsFor 返回 (driver, accountType, preset, oauthType) 的
// 凭据字段元数据副本；未注册组合返回 nil（buildConnectorOptionRecords 只消费
// 注册组合）。volcengine 的语音凭据只属于 openspeech 连接，不能按 driver
// 整体追加：ark 连接（chat/video/image）不承接语音域，投影语音字段会让 P5
// 渲染出无法派发的假输入。
func connectorCredentialFieldsFor(driver, accountType, preset, oauthType string) []ConnectorCredentialField {
	var fields []ConnectorCredentialField
	switch accountType {
	case AccountTypeAPIKey:
		fields = append(fields, connectorAPIKeyCredentialFields...)
		if preset == PresetVolcengineOpenSpeech {
			fields = append(fields, connectorVolcengineSpeechCredentialFields...)
		}
	case AccountTypeOAuth:
		switch driver {
		case DriverAnthropic:
			fields = append(fields, connectorAnthropicOAuthCredentialFields...)
		case DriverGPT:
			fields = append(fields, connectorGPTOAuthCredentialFields...)
		default:
			fields = append(fields, connectorOAuthCredentialFields...)
		}
	case AccountTypeGoogleOAuth:
		fields = append(fields, connectorGoogleOAuthCredentialFieldsFor(oauthType)...)
	}
	return fields
}

// ---------------------------------------------------------------------------
// vendor × domain 默认 exact 具体名（vendor 默认清单按内置目录归域）
// ---------------------------------------------------------------------------

// connectorDomainDefaultModels 是一个 vendor × domain 的默认支持项声明：
// Models 非空或 NoDefault 显式为真（带判定依据），二者互斥、不得同时为空。
type connectorDomainDefaultModels struct {
	// Models 是默认 exact 支持项；顺序保持 vendor 默认清单原序（运营优先
	// 级语义，非 ASCII 排序）。
	Models []ConnectorDefaultModel
	// NoDefault 显式声明该 vendor × domain 无默认具体名。
	NoDefault bool
	// NoDefaultReason 记录判定依据（归域/清单证据），NoDefault 时恒非空。
	NoDefaultReason string
}

// noVendorDefault 是「vendor 默认清单无该域条目」的显式 no_default 声明
// （跨域混装清单归域后该域为空；不从内置目录另补默认名，理由见文件头）。
func noVendorDefault(reason string) connectorDomainDefaultModels {
	return connectorDomainDefaultModels{NoDefault: true, NoDefaultReason: reason}
}

func exactModels(models ...string) connectorDomainDefaultModels {
	entries := make([]ConnectorDefaultModel, 0, len(models))
	for _, model := range models {
		entries = append(entries, ConnectorDefaultModel{Model: model, MatchMode: ConnectorModelMatchModeExact})
	}
	return connectorDomainDefaultModels{Models: entries}
}

// connectorVendorDomainDefaults 是九家 vendor × 六域默认矩阵的唯一定义。
// 归域依据（内置目录行的 Mode / SupportedAPIProtocolsJSON，逐条核对见
// 计划-20261125T134956381Z §8 盘点与本包测试）：
//   - gpt：清单 9 条全部目录 Mode=chat；video/audio/image/embedding 域
//     清单无条目（sora/tts/whisper/image 系仅在内置目录计价层，非运营默认）。
//   - xai：grok-4.7/4.6/4.5 目录 chat；grok-imagine-video-1.5 目录 video；
//     image 域清单无条目（grok-imagine-image 系仅目录行）。
//   - deepseek：3 条目录 chat（两个 preset 共用 vendor 目录，同名默认）。
//   - anthropic：4 条目录 chat。
//   - gemini：4 条目录 chat；video（veo 系）/audio（TTS 系）清单无条目。
//   - glm：8 条目录 chat；video（cogvideox）/audio 清单无条目。
//   - minimax：MiniMax-Hailuo-2.3 目录 video；speech-2.8-turbo 目录 audio。
//   - volcengine：doubao-seedance-2-0-mini-260615 目录 video（ark 档案）；
//     volc.seedasr.auc 目录 audio（openspeech 长转写的上游资源标识，目录
//     Mode=audio 可判定）；chat/image 清单无条目。
//   - qwen：wan2.2-t2v-plus 目录 video；chat/audio/embedding/rerank 清单
//     无条目（qwen chat 目录行存在但非运营默认）。
var connectorVendorDomainDefaults = map[string]map[string]connectorDomainDefaultModels{
	VendorGPT: {
		DomainChat: exactModels(
			"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-terra", "gpt-6.1-sol",
			"gpt-6-sol", "gpt-6-luna", "gpt-6-astra", "gpt-5.6-terra", "gpt-5.6-sol",
		),
		DomainVideo:     noVendorDefault("vendor 默认清单无 video 域条目（sora 系仅在内置目录计价层）"),
		DomainAudio:     noVendorDefault("vendor 默认清单无 audio 域条目（tts/whisper 系仅在内置目录计价层）"),
		DomainImage:     noVendorDefault("vendor 默认清单无 image 域条目"),
		DomainEmbedding: noVendorDefault("vendor 默认清单无 embedding 域条目"),
	},
	VendorXAI: {
		DomainChat:  exactModels("grok-4.7", "grok-4.6", "grok-4.5"),
		DomainVideo: exactModels("grok-imagine-video-1.5"),
		DomainImage: noVendorDefault("vendor 默认清单无 image 域条目（grok-imagine-image 系仅目录行）"),
	},
	VendorDeepSeek: {
		DomainChat: exactModels("deepseek-flash", "deepseek-v4.1-flash", "deepseek-v4-pro"),
	},
	VendorAnthropic: {
		DomainChat: exactModels("claude-opus-5-5", "claude-fable-5-1", "claude-opus-5", "claude-sonnet-5"),
	},
	VendorGemini: {
		DomainChat:  exactModels("gemini-3.8-flash", "gemini-3.7-flash", "gemini-3.6-flash", "gemini-3.5-flash-lite"),
		DomainVideo: noVendorDefault("vendor 默认清单无 video 域条目（veo 系仅目录行）"),
		DomainAudio: noVendorDefault("vendor 默认清单无 audio 域条目（TTS 系仅目录行）"),
	},
	VendorGLM: {
		DomainChat: exactModels(
			"glm-5.4", "glm-5.3", "glm-5.2", "glm-5.1",
			"glm-5", "glm-5-turbo", "glm-4.7-flashx", "glm-4.7-flash",
		),
		DomainVideo: noVendorDefault("vendor 默认清单无 video 域条目（cogvideox 系仅目录行）"),
		DomainAudio: noVendorDefault("vendor 默认清单无 audio 域条目"),
	},
	VendorMiniMax: {
		DomainVideo: exactModels("MiniMax-Hailuo-2.3"),
		DomainAudio: exactModels("speech-2.8-turbo"),
	},
	VendorVolcengine: {
		DomainChat:  noVendorDefault("vendor 默认清单无 chat 域条目（doubao chat 系仅目录行）"),
		DomainVideo: exactModels("doubao-seedance-2-0-mini-260615"),
		DomainImage: noVendorDefault("vendor 默认清单无 image 域条目（seedream 系仅目录行）"),
		DomainAudio: exactModels("volc.seedasr.auc"),
	},
	VendorQwen: {
		DomainChat:      noVendorDefault("vendor 默认清单无 chat 域条目（qwen chat 系仅目录行）"),
		DomainVideo:     exactModels("wan2.2-t2v-plus"),
		DomainAudio:     noVendorDefault("vendor 默认清单无 audio 域条目"),
		DomainEmbedding: noVendorDefault("vendor 默认清单无 embedding 域条目"),
		DomainRerank:    noVendorDefault("vendor 默认清单无 rerank 域条目"),
	},
}

// connectorDomainDefaultsFor 返回 vendor × domain 的默认声明。矩阵缺键属于
// 注册表数据缺口：运行期按显式 no_default 表达，但包初始化会先遍历全部允许
// 组合，缺键直接 panic（见 validateConnectorDomainDefaults），不允许静默
// 兜底成“无默认”而让新连接器绕过矩阵守护。
func connectorDomainDefaultsFor(vendor, domain string) connectorDomainDefaultModels {
	domains := connectorVendorDomainDefaults[vendor]
	if domains == nil {
		return noVendorDefault("vendor 未登记默认矩阵（注册表数据缺口）")
	}
	if entry, ok := domains[domain]; ok {
		return entry
	}
	return noVendorDefault("vendor 默认清单无该域条目")
}

// validateConnectorDomainDefaults 在包初始化时校验默认矩阵覆盖全部允许的
// (vendor, domain) 组合：矩阵以 vendor 为粒度，同一 vendor 的多个 preset
// 共享默认声明。缺键即数据缺口，必须显式补 no_default 而不是靠运行期兜底。
func validateConnectorDomainDefaults() {
	for _, combo := range connectorCombos {
		if domains := connectorVendorDomainDefaults[combo.Vendor]; domains == nil {
			panic("connector registry: vendor 默认矩阵缺少 vendor " + combo.Vendor)
		} else if _, ok := domains[combo.Domain]; !ok {
			panic("connector registry: vendor 默认矩阵缺少组合 " + combo.Vendor + " × " + combo.Domain + "（必须显式声明默认模型或 no_default）")
		}
	}
}

// ---------------------------------------------------------------------------
// 连接器清单派生（grouping AllowedConnectorCombos，禁止另建第二份组合清单）
// ---------------------------------------------------------------------------

// connectorOptionRecord 是连接器投影的内部行：公开形状已含分组维度
// （vendorCode/accountType/oauthType/preset），不再另存副本。
type connectorOptionRecord struct {
	ConnectorOption
}

// connectorOptionRecords 是全部连接器投影的排序稳定清单（连接器 = driver ×
// 账户类型 × oauth type × preset；gemini google_oauth 三种 oauth type 各一
// 行），与 AllowedConnectorCombos 同一排序规则（driver、accountType、
// oauthType、preset 字典序），分组直接沿用组合清单的相邻性。
var connectorOptionRecords = buildConnectorOptionRecords()

func init() {
	// 包初始化即校验默认矩阵覆盖全部允许组合：缺键是注册表数据缺口，
	// 不允许拖到运行期被静默兜底成 no_default。
	validateConnectorDomainDefaults()
	validateConnectorDefaultPresets()
}

func buildConnectorOptionRecords() []connectorOptionRecord {
	var (
		records []connectorOptionRecord
		current *connectorOptionRecord
	)
	flush := func() {
		if current != nil {
			records = append(records, *current)
		}
	}
	for _, combo := range connectorCombos {
		if current != nil && current.id() == connectorOptionID(combo.Driver, combo.AccountType, combo.OAuthType, combo.Preset) {
			current.Domains = appendUniqueDomain(current.Domains, combo.Domain)
			continue
		}
		flush()
		driver, ok := connectorDriverRecordIndex[combo.Driver]
		if !ok {
			panic("connector registry: 连接器投影引用了未注册 driver " + combo.Driver)
		}
		preset, ok := connectorPresetRecordIndex[combo.Preset]
		if !ok {
			panic("connector registry: 连接器投影引用了未注册 preset " + combo.Preset)
		}
		var oauth *ConnectorOAuthInfo
		if combo.AccountType == AccountTypeOAuth || combo.AccountType == AccountTypeGoogleOAuth {
			endpoints, ok := connectorOAuthEndpointRows[combo.Driver]
			if !ok {
				panic("connector registry: OAuth 连接器缺少托管端点 " + combo.Driver)
			}
			endpoints.OAuthType = combo.OAuthType
			oauth = &endpoints
		}
		var surface *string
		if preset.Surface != "" {
			value := preset.Surface
			surface = &value
		}
		current = &connectorOptionRecord{
			ConnectorOption: ConnectorOption{
				ConnectorID:               connectorOptionID(combo.Driver, combo.AccountType, combo.OAuthType, combo.Preset),
				DisplayName:               connectorDisplayName(combo.Driver, combo.AccountType, combo.OAuthType, combo.Preset),
				Domains:                   []string{combo.Domain},
				VendorCode:                driver.Vendor,
				DriverCode:                combo.Driver,
				AccountType:               combo.AccountType,
				OAuthType:                 combo.OAuthType,
				ProtocolProfileID:         combo.Preset,
				ProviderProtocolProfileID: preset.ProfileID,
				DefaultProtocolProfile:    connectorDefaultPresetByVendor[driver.Vendor] == combo.Preset,
				ProtocolSurfaceCode:       surface,
				CredentialFields:          connectorCredentialFieldsFor(combo.Driver, combo.AccountType, combo.Preset, combo.OAuthType),
				DefaultBaseURL:            preset.DefaultBaseURL,
				OAuth:                     oauth,
			},
		}
	}
	flush()
	return records
}

// id 返回记录的连接器 ID（buildConnectorOptionRecords 分组键）。
func (r *connectorOptionRecord) id() string {
	return connectorOptionID(r.DriverCode, r.AccountType, r.OAuthType, r.ProtocolProfileID)
}

// connectorOptionID 组装连接器 ID：`<driver>.<accountType>.[<oauthType>.]<preset>`。
// 组成段均不含 "."，ID 可稳定反解（同一 vendor 的 API Key/OAuth 行不可混淆，
// google_oauth 三种 oauth type 各成一连接器）。
func connectorOptionID(driver, accountType, oauthType, preset string) string {
	parts := []string{driver, accountType}
	if oauthType != "" {
		parts = append(parts, oauthType)
	}
	parts = append(parts, preset)
	return strings.Join(parts, ".")
}

// connectorDisplayName 组装连接器显示名：vendor · 协议档案 · 账户类型
// （google_oauth 追加 oauth type 段）。
func connectorDisplayName(driver, accountType, oauthType, preset string) string {
	vendor := connectorDriverRecordIndex[driver].Vendor
	parts := []string{
		connectorVendorDisplayNames[vendor],
		connectorPresetDisplayNames[preset],
		connectorAccountTypeDisplayNames[accountType],
	}
	if oauthType != "" {
		parts = append(parts, oauthType)
	}
	return strings.Join(parts, " · ")
}

func appendUniqueDomain(domains []string, domain string) []string {
	for _, existing := range domains {
		if existing == domain {
			return domains
		}
	}
	return append(domains, domain)
}

// ---------------------------------------------------------------------------
// 公开 API（投影只读面）
// ---------------------------------------------------------------------------

// IsValidConnectorDomain 判定 domain 是否为注册表六值能力域之一
// （chat/embedding/rerank/video/audio/image）；投影接口对未知域 400。
func IsValidConnectorDomain(domain string) bool {
	_, ok := capabilityDomainLanes[domain]
	return ok
}

// connectorOptions 返回全部连接器投影（排序稳定清单的独立副本）。仅供包内
// 测试与全量形状守护使用；对外路由只暴露按域投影，因为 defaultSupportedModels
// 与 endpointModeCombos 都是 domain 的函数，脱离 domain 的全量返回没有合法
// 契约语义（默认名/modes 只能是 nil，JSON 为 null）。
func connectorOptions() []ConnectorOption {
	options := make([]ConnectorOption, len(connectorOptionRecords))
	for index, record := range connectorOptionRecords {
		options[index] = record.ConnectorOption
	}
	return options
}

// ConnectorOptionsForDomain 返回指定能力域的连接器投影：仅保留支持该域的
// 连接器；defaultSupportedModels 为该域默认 exact 具体名（no_default 组合
// 为空数组）；endpointModeCombos 在 chat 域复用 AllowedEndpointModeCombos
// 的连接器 mode 集、五域显式空数组。未知域返回空切片（HTTP 层按 400 拒绝）。
// 返回值为独立副本，调用方可安全修改。
func ConnectorOptionsForDomain(domain string) []ConnectorOption {
	if !IsValidConnectorDomain(domain) {
		return []ConnectorOption{}
	}
	options := make([]ConnectorOption, 0, len(connectorOptionRecords))
	for _, record := range connectorOptionRecords {
		if !containsDomain(record.Domains, domain) {
			continue
		}
		projected := record.ConnectorOption
		projected.Domains = append([]string(nil), record.Domains...)
		projected.CredentialFields = append([]ConnectorCredentialField(nil), record.CredentialFields...)
		if record.OAuth != nil {
			oauth := *record.OAuth
			projected.OAuth = &oauth
		}
		defaults := connectorDomainDefaultsFor(record.VendorCode, domain)
		// no_default 在 wire 上必须是空数组而不是 null：前端按数组消费
		//（设计 §304 固定字段 defaultSupportedModels）。
		projected.DefaultSupportedModels = make([]ConnectorDefaultModel, 0, len(defaults.Models))
		projected.DefaultSupportedModels = append(projected.DefaultSupportedModels, defaults.Models...)
		projected.EndpointModeCombos = connectorEndpointModesFor(record, domain)
		options = append(options, projected)
	}
	return options
}

// connectorEndpointModesFor 返回连接器在指定域的 endpoint mode 组合：chat 域
// 复用 AllowedEndpointModeCombos（60 条 chat 单 mode 组合）按连接器五元组
// 过滤；五域显式空数组（不展开 mode，五域退役设计 §3）。
func connectorEndpointModesFor(record connectorOptionRecord, domain string) []string {
	if domain != DomainChat {
		return []string{}
	}
	modes := []string{}
	for _, combo := range endpointModeCombos {
		if combo.Driver == record.DriverCode && combo.AccountType == record.AccountType &&
			combo.OAuthType == record.OAuthType && combo.Preset == record.ProtocolProfileID {
			modes = append(modes, combo.Mode)
		}
	}
	return modes
}

func containsDomain(domains []string, domain string) bool {
	for _, existing := range domains {
		if existing == domain {
			return true
		}
	}
	return false
}
