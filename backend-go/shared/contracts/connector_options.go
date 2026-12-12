// connector_options.go —— 连接器投影数据：displayName、credentialFields、
// 协议族与 vendor × domain 默认 exact 具体名的编译期唯一事实源
// （自定义模型与模型映射设计 §11.1/§12、投影接口固定契约 §304 与
// 接口契约与权限矩阵 `GET /__aisys__/api/accounts/connector-options` 目标载荷）。
//
// 数据来源与归域规则（设计 §11.1：registry 数据补齐是 P0/P2 的前置）：
//   - displayName：vendor/preset 显示标签的组合，vendor 标签与 maintenance
//     seed 的 vendors 行 Name 同源（pg_schema.go pgSeedProviders）；
//   - credentialFields：键/标签/输入类型/必填/敏感，取值依据 gateway 写侧
//     API Key 凭据校验器（accounts/credentials_normalize.go 的 api_key
//     allowlist 与必填规则）与既有前端表单字段，不在投影层发明键名；
//   - 协议族（openai/anthropic/gemini/media）：由 preset 的 Surface 派生，
//     是账户创建/编辑唯一的协议选择维度；OAuth 托管端点与 oauthType 已随
//     OAuth 账户退场删除；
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
//   - 连接器 = 可选连接档案（preset）；OAuth 退场后不再有账户类型维度。
//     connectorId 固定为 `<driver>.<preset>`。
//   - 身份字段一等投影：vendorCode/driverCode/protocolFamily/protocolSurfaceCode
//     直接来自 registry 行，前端构造创建载荷时不得从 connectorId 反解；
//     protocolSurfaceCode 对纯媒体 preset 为 JSON null。
//   - protocolProfileId 投影 preset code：registry 的连接预设即协议档案
//     （绑定协议面与 operation templates）。目标创建载荷使用 protocolFamily +
//     baseUrl，历史 provider_protocol_profile_id 命名空间不再作为创建输入。
//   - chat 域 endpointModeCombos 复用 AllowedEndpointModeCombos（59 条 chat
//     域单 mode 组合）按连接器过滤；五域（image/audio/video/embedding/
//     rerank）显式空数组（不展开 mode，五域退役设计 §3）。
//   - protocolFaces 投影账户级可选协议面：chat 域取自 registry 面声明表，
//     五域投影单元素域名面（2026-11-30 账户协议面选择改造）。
//   - 本文件的投影数据不进入 RegistryFingerprint：既有 canonical JSON 元素
//     字段与算法（§1.1 :56）零改动；fingerprint 只随 registry 的组合行、
//     词表、模板或 default_base_url 变化。
package contracts

import "strings"

// ConnectorModelMatchModeExact 是 vendor × domain 默认支持项的目标态
// matchMode（自定义模型与模型映射设计 §5.1/§304：目标态默认只用 exact）。
const ConnectorModelMatchModeExact = "exact"

// 凭据字段输入类型（设计 §304：输入类型；password 表示敏感输入渲染）。
const (
	ConnectorCredentialInputText     = "text"
	ConnectorCredentialInputPassword = "password"
)

// ---------------------------------------------------------------------------
// 投影载荷类型（§304 固定字段，JSON 键名即接口契约）
// ---------------------------------------------------------------------------

// ConnectorCredentialField 是连接器凭据字段的投影元数据（键、标签、输入
// 类型、必填、敏感）。只描述字段形状，不携带任何凭据值。
type ConnectorCredentialField struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	InputType string `json:"inputType"`
	Required  bool   `json:"required"`
	Sensitive bool   `json:"sensitive"`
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
// 任何凭据值或内部注册表对象）。身份字段（vendorCode/driverCode/
// protocolFamily/protocolSurfaceCode）是注册表既有事实的忠实投影；前端不得
// 从 connectorId 反解或硬编码连接器清单。
type ConnectorOption struct {
	ConnectorID string   `json:"connectorId"`
	DisplayName string   `json:"displayName"`
	Domains     []string `json:"domains"`
	VendorCode  string   `json:"vendorCode"`
	DriverCode  string   `json:"driverCode"`
	// ProtocolFamily 是由 preset Surface 派生的协议族
	// （openai/anthropic/gemini/media），创建/编辑表单的协议单选直接消费。
	ProtocolFamily string `json:"protocolFamily"`
	// ProtocolProfileID 是 registry 连接预设 code（15 值），即协议档案身份；
	// 不作为创建载荷输入，服务端由 protocolFamily 派生。
	ProtocolProfileID string `json:"protocolProfileId"`
	// DefaultProtocolProfile 标记该连接器所属 preset 是其 vendor 的新建默认
	// 协议档案（`connectorDefaultPresetByVendor`）。同一 vendor 下所有连接器
	// 里恰有一个 preset 的全行带该标记；前端据此选定创建表单的初始协议。
	DefaultProtocolProfile bool `json:"defaultProtocolProfile"`
	// ProtocolSurfaceCode 是连接的 protocol_surface_code（纯媒体 preset 为 null）。
	ProtocolSurfaceCode *string `json:"protocolSurfaceCode"`
	// ProtocolFaces 是账户创建可选的协议面（chat 域 = preset 面声明表，五域 =
	// 单元素域名面）。面锁定是账户级 mode 收窄，协议族身份仍由
	// ProtocolFamily/ProtocolProfileID 派生。
	ProtocolFaces []ProtocolFace `json:"protocolFaces"`
	// DomainProtocol 是该连接档案在请求能力域的上游协议身份（2026-12-02
	// 五域协议选择）：仅五域按域投影携带，前端按 code 归组为表单「协议」
	// 下拉，label 为显示名；chat 域与全量形状守护（connectorOptions()）为
	// nil，omitempty 保证 JSON 不出现该键，chat 响应字节形状不变。
	DomainProtocol         *ConnectorDomainProtocol   `json:"domainProtocol,omitempty"`
	CredentialFields       []ConnectorCredentialField `json:"credentialFields"`
	DefaultBaseURL         string                     `json:"defaultBaseUrl"`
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
	VendorMoonshot:   "Kimi",
	// 2026-12-02 通用中转批：管理面新建账户缺省供应商，供应商只作为模型
	// 广场的模型分类。
	VendorGeneric: "通用中转",
}

// connectorDefaultPresetByVendor 是每个 vendor 的新建默认协议档案（preset）。
// 这是运营事实的 registry 投影（与 displayName/凭据字段同层），不是前端清单
// 的第二份副本：创建表单按投影的 DefaultProtocolProfile 标记选初始档案，禁止
// 前端按 preset 字典序猜（DeepSeek/GLM 的 Anthropic 档会排在 OpenAI 档之前，
// 字典序会把默认档案错指到 Anthropic 面）。每 vendor 恰一条；包初始化校验
// 该 preset 确实出现在此 vendor 的连接组合中，缺项/错项直接 panic。
// 2026-12-01 放宽批：minimax 默认档从媒体档改为对话 OpenAI 档（chat 域创建
// 表单默认态落到有效协议选项；媒体域由前端 mediaDomainFallbackChoice 自动
// 切回 minimax_media，公开面/导入缺省族随之变为 openai）。
var connectorDefaultPresetByVendor = map[string]string{
	VendorGPT:        PresetGPTOpenAIV1,
	VendorXAI:        PresetXAIOpenAIV1,
	VendorDeepSeek:   PresetDeepSeekOpenAIV1,
	VendorAnthropic:  PresetAnthropicV1,
	VendorGemini:     PresetGeminiNativeV1Beta,
	VendorGLM:        PresetGLMGeneralOpenAIV1,
	VendorMiniMax:    PresetMiniMaxOpenAIV1,
	VendorVolcengine: PresetVolcengineArk,
	VendorQwen:       PresetQwenDashScope,
	VendorMoonshot:   PresetMoonshotOpenAIV1,
	// 2026-12-02 通用中转批：generic 缺省走 OpenAI 兼容档（chat 表单默认
	// Chat Completions）。
	VendorGeneric: PresetGenericOpenAIV1,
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

// connectorPresetDisplayNames 是 20 个连接预设的显示标签（协议档案名）。
// 2026-12-01 用户裁决：档案名只用协议名（面词汇），**禁止出现协议族名**
// （OpenAI / Anthropic）与平台/产品名（DashScope / Ark / Openspeech）——
// 档案名与厂商名拼成「厂商 · 协议」，即该连接档案对外声称的协议。多面
// 档案按面声明序以「 / 」连接；纯媒体档案用域名。Kimi 两档、Anthropic
// 兼容层旧文案中的 OpenAI / Anthropic 字样同批移除。
var connectorPresetDisplayNames = map[string]string{
	PresetGPTOpenAIV1:            "Chat Completions / Responses",
	PresetXAIOpenAIV1:            "Chat Completions / Responses",
	PresetDeepSeekOpenAIV1:       "Chat Completions / Responses",
	PresetDeepSeekAnthropicV1:    "Messages",
	PresetAnthropicV1:            "Messages",
	PresetAnthropicOpenAIV1:      "Chat Completions",
	PresetGeminiOpenAIChatV1Beta: "Chat Completions",
	PresetGeminiNativeV1Beta:     "Gemini GenerateContent",
	PresetGLMGeneralOpenAIV1:     "Chat Completions / Responses",
	PresetGLMCodingAnthropicV1:   "Messages",
	PresetMiniMaxMedia:           "视频 / 音频",
	PresetMiniMaxOpenAIV1:        "Chat Completions / Responses",
	PresetMiniMaxAnthropicV1:     "Messages",
	PresetVolcengineArk:          "Chat Completions / Responses",
	PresetVolcengineOpenSpeech:   "音频",
	PresetVolcengineAnthropicV1:  "Messages",
	PresetQwenDashScope:          "Chat Completions / Responses",
	PresetQwenAnthropicV1:        "Messages",
	PresetMoonshotOpenAIV1:       "Chat Completions / Responses",
	PresetMoonshotAnthropicV1:    "Messages",
	// 2026-12-02 通用中转批：档案名只描述协议面，不出现「通用」之外的平台名。
	PresetGenericOpenAIV1:     "Chat Completions / Responses",
	PresetGenericAnthropicV1:  "Messages",
	PresetGenericGeminiV1Beta: "Gemini GenerateContent",
}

// ---------------------------------------------------------------------------
// 凭据字段元数据（写侧 API Key 凭据归一化的投影）
// ---------------------------------------------------------------------------

var (
	// connectorAPIKeyCredentialFields 是 API Key 连接器的通用凭据字段：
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
)

// connectorCredentialFieldsFor 返回 (driver, preset) 的凭据字段元数据副本。
// OAuth 退场后只有 API Key 一种凭据形态。volcengine 的语音凭据只属于
// openspeech 连接，不能按 driver 整体追加：ark 连接（chat/video/image）不
// 承接语音域，投影语音字段会让表单渲染出无法派发的假输入。
func connectorCredentialFieldsFor(driver, preset string) []ConnectorCredentialField {
	fields := append([]ConnectorCredentialField(nil), connectorAPIKeyCredentialFields...)
	if driver == DriverVolcengine && preset == PresetVolcengineOpenSpeech {
		fields = append(fields, connectorVolcengineSpeechCredentialFields...)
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

// connectorVendorDomainDefaults 是十家 vendor × 六域默认矩阵的唯一定义。
// 归域依据（内置目录行的 Mode / SupportedAPIProtocolsJSON，逐条核对见
// 计划-20261125T134956381Z §8 盘点与本包测试）：
//   - gpt：清单 10 条全部目录 Mode=chat；video/audio/image/embedding 域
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
//   - moonshot（Kimi）：三个 K3 模型目录 chat（OpenAI Chat/Responses 与
//     Anthropic Messages 共用 vendor 目录，同名默认）；官方文档索引无
//     embedding/rerank 与图像/音频/视频生成 API，五域显式 no_default。
var connectorVendorDomainDefaults = map[string]map[string]connectorDomainDefaultModels{
	VendorGPT: {
		DomainChat: exactModels(
			"gpt-6.3-astra", "gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-terra",
			"gpt-6.1-sol", "gpt-6-sol", "gpt-6-luna", "gpt-6-astra",
			"gpt-5.6-terra", "gpt-5.6-sol",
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
		// 2026-12-01 官方文档放宽批：对话域开通——官方 OpenAI 兼容/Responses/
		// Anthropic 兼容三面文档同列现役对话模型 MiniMax-M3.1-Flash 与
		// MiniMax-M3（M2 系列已下线）。
		DomainChat:  exactModels("MiniMax-M3.1-Flash", "MiniMax-M3"),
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
	VendorMoonshot: {
		DomainChat:      exactModels("kimi-k3.1-pro", "kimi-k3.1-pro-highspeed", "kimi-k3"),
		DomainEmbedding: noVendorDefault("官方文档索引无 embedding 对应 API"),
		DomainRerank:    noVendorDefault("官方文档索引无 rerank 对应 API"),
		DomainVideo:     noVendorDefault("官方文档索引无视频生成对应 API"),
		DomainAudio:     noVendorDefault("官方文档索引无音频对应 API"),
		DomainImage:     noVendorDefault("官方文档索引无图像生成对应 API"),
	},
	// 2026-12-02 通用中转批：generic 没有内置模型清单与 vendor 默认支持项，
	// 六域全部显式 no_default（账户创建由用户填写支持模型；上游模型同步按
	// 域目录匹配候选，不自动写入未知名称）。
	VendorGeneric: {
		DomainChat:      noVendorDefault("通用中转账户无内置默认模型，由用户填写支持模型"),
		DomainEmbedding: noVendorDefault("通用中转账户无内置默认模型，由用户填写支持模型"),
		DomainRerank:    noVendorDefault("通用中转账户无内置默认模型，由用户填写支持模型"),
		DomainVideo:     noVendorDefault("通用中转账户无内置默认模型，由用户填写支持模型"),
		DomainAudio:     noVendorDefault("通用中转账户无内置默认模型，由用户填写支持模型"),
		DomainImage:     noVendorDefault("通用中转账户无内置默认模型，由用户填写支持模型"),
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
// （vendorCode/protocolFamily/preset），不再另存副本。
type connectorOptionRecord struct {
	ConnectorOption
}

// connectorOptionRecords 是全部连接器投影的排序稳定清单（连接器 = driver ×
// preset），与 AllowedConnectorCombos 同一排序规则（driver、preset 字典序），
// 分组直接沿用组合清单的相邻性。
var connectorOptionRecords = buildConnectorOptionRecords()

func init() {
	// 包初始化即校验默认矩阵覆盖全部允许组合：缺键是注册表数据缺口，
	// 不允许拖到运行期被静默兜底成 no_default。
	validateConnectorDomainDefaults()
	validateConnectorDefaultPresets()
	// 五域上游协议登记与连接组合双向一致：漏登记或多登记同样在启动期
	// panic，不把缺口留到投影运行期。
	validateConnectorDomainProtocols()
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
		if current != nil && current.id() == connectorOptionID(combo.Driver, combo.Preset) {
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
		var surface *string
		if preset.Surface != "" {
			value := preset.Surface
			surface = &value
		}
		current = &connectorOptionRecord{
			ConnectorOption: ConnectorOption{
				ConnectorID:            connectorOptionID(combo.Driver, combo.Preset),
				DisplayName:            connectorDisplayName(combo.Driver, combo.Preset),
				Domains:                []string{combo.Domain},
				VendorCode:             driver.Vendor,
				DriverCode:             combo.Driver,
				ProtocolFamily:         combo.ProtocolFamily,
				ProtocolProfileID:      combo.Preset,
				DefaultProtocolProfile: connectorDefaultPresetByVendor[driver.Vendor] == combo.Preset,
				ProtocolSurfaceCode:    surface,
				CredentialFields:       connectorCredentialFieldsFor(combo.Driver, combo.Preset),
				DefaultBaseURL:         preset.DefaultBaseURL,
			},
		}
	}
	flush()
	return records
}

// id 返回记录的连接器 ID（buildConnectorOptionRecords 分组键）。
func (r *connectorOptionRecord) id() string {
	return connectorOptionID(r.DriverCode, r.ProtocolProfileID)
}

// connectorOptionID 组装连接器 ID：`<driver>.<preset>`。组成段均不含 "."，
// ID 可稳定反解。
func connectorOptionID(driver, preset string) string {
	return driver + "." + preset
}

// connectorDisplayName 组装连接器显示名：vendor · 协议档案。
func connectorDisplayName(driver, preset string) string {
	vendor := connectorDriverRecordIndex[driver].Vendor
	return connectorVendorDisplayNames[vendor] + " · " + connectorPresetDisplayNames[preset]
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
// 测试与全量形状守护使用；对外路由只暴露按域投影，因为 protocolFaces、
// defaultSupportedModels 与 endpointModeCombos 都是 domain 的函数，脱离
// domain 的全量返回没有合法契约语义（只能是 nil，JSON 为 null）。
func connectorOptions() []ConnectorOption {
	options := make([]ConnectorOption, len(connectorOptionRecords))
	for index, record := range connectorOptionRecords {
		options[index] = record.ConnectorOption
	}
	return options
}

// ConnectorOptionsForDomain 返回指定能力域的连接器投影：仅保留支持该域的
// 连接器；protocolFaces 为账户级可选协议面（chat 域按 preset 面声明表，
// 五域单元素域名面）；五域 domainProtocol 为该连接档案在此能力域的上游协议
// （chat 域不携带）；defaultBaseUrl 为按域能力投影的缺省 base_url
//（PresetDefaultBaseURLForDomain：qwen_dashscope 对话/向量档 compatible-mode
// 版本根、重排/视频/音频档 api/v1 版本根，其余 preset 同 preset 级值；
// 2026-12-06 用户裁决废除 R6 origin 特例）；defaultSupportedModels 为该域
// 默认 exact 具体名（no_default 组合为空数组）；endpointModeCombos 在 chat
// 域复用 AllowedEndpointModeCombos 的连接器 mode 集、五域显式空数组。未知域
// 返回空切片（HTTP 层按 400 拒绝）。返回值为独立副本，调用方可安全修改。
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
		projected.DefaultBaseURL = PresetDefaultBaseURLForDomain(record.ProtocolProfileID, domain)
		projected.ProtocolFaces = ProtocolFacesForPresetDomain(record.ProtocolProfileID, domain)
		if domain != DomainChat {
			// 五域按域投影上游协议（协议身份与 protocolFaces 的域名面是两个
			// 维度）；登记缺失属于注册表损坏，包初始化已拦，运行期直接 panic。
			protocol, ok := DomainProtocolForPresetDomain(record.ProtocolProfileID, domain)
			if !ok {
				panic("connector registry: 连接器 " + record.ConnectorID + " 在域 " + domain + " 缺少上游协议登记")
			}
			projected.DomainProtocol = &protocol
		}
		projected.CredentialFields = append([]ConnectorCredentialField(nil), record.CredentialFields...)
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
// 复用 AllowedEndpointModeCombos（59 条 chat 单 mode 组合）按连接器
// (driver, preset) 过滤；五域显式空数组（不展开 mode，五域退役设计 §3）。
func connectorEndpointModesFor(record connectorOptionRecord, domain string) []string {
	if domain != DomainChat {
		return []string{}
	}
	modes := []string{}
	for _, combo := range endpointModeCombos {
		if combo.Driver == record.DriverCode && combo.Preset == record.ProtocolProfileID {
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
