// connector_domain_protocols.go —— 五域（视频 / 音频 / 图像 / 向量 / 重排）
// 上游协议登记表：preset × domain → {code, label}。它是 connector-options
// `domainProtocol` 投影与前端五域表单「协议」下拉的唯一事实源
// （供应商与上游协议面重构设计 §8「五域协议选择」）。
//
// 归组依据：同一域内 adapter 选择、URL 构造与鉴权走同一条实现路径的连接
// 档案归为同一种协议（归组事实由媒体派发适配器的选择逻辑决定）：
//   - gpt ≡ generic：视频 / 音频 / 图像 / 向量四域走 OpenAI 默认媒体适配器路径（重排仅通用中转）；
//   - xAI 与火山方舟的图像 ≡ OpenAI Images（图像四家同一适配器）；
//   - 通义百炼的向量 ≡ OpenAI Embeddings（compatible-mode）。
//
// 协议是表单「协议」下拉的身份；五域账户的 protocol_face 仍是能力域名
// （ProtocolFaceVideo / ProtocolFaceAudio / ProtocolFaceImage /
// ProtocolFaceEmbedding / ProtocolFaceRerank），两个维度不得互相替代。
// 登记表不进入 RegistryFingerprint：投影字段不改变既有 canonical JSON 契约。
package contracts

// ConnectorDomainProtocol 是连接档案在某能力域的上游协议身份。Code 是该
// 协议在域内的稳定 code（同协议多档案同值），Label 是表单显示名：通用中转
// 项统一为「通用中转（OpenAI 兼容）」不加「默认」后缀，厂商原生项为
// 「厂商 · 协议名」。
type ConnectorDomainProtocol struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// connectorDomainProtocolCompatLabel 是五域通用中转协议的统一显示名。
const connectorDomainProtocolCompatLabel = "通用中转（OpenAI 兼容）"

// connectorDomainProtocols 是五域上游协议的登记表（preset → domain →
// 协议）。与 connectorCombos 同口径：域 ≠ chat 的每个连接组合必须恰有一条
// 登记，登记表也不得出现 connectorCombos 之外的组合（包初始化 panic）。
var connectorDomainProtocols = map[string]map[string]ConnectorDomainProtocol{
	// generic 通用中转：五域全部按 OpenAI 默认媒体适配器路径承接。
	PresetGenericOpenAIV1: {
		DomainVideo:     {Code: "openai_videos", Label: connectorDomainProtocolCompatLabel},
		DomainAudio:     {Code: "openai_audio", Label: connectorDomainProtocolCompatLabel},
		DomainImage:     {Code: "openai_images", Label: connectorDomainProtocolCompatLabel},
		DomainEmbedding: {Code: "openai_embeddings", Label: connectorDomainProtocolCompatLabel},
		DomainRerank:    {Code: "openai_rerank", Label: connectorDomainProtocolCompatLabel},
	},
	// gpt ≡ generic：视频 / 音频 / 图像 / 向量四域走 OpenAI 默认媒体适配器路径（重排仅 generic）。
	PresetGPTOpenAIV1: {
		DomainVideo:     {Code: "openai_videos", Label: connectorDomainProtocolCompatLabel},
		DomainAudio:     {Code: "openai_audio", Label: connectorDomainProtocolCompatLabel},
		DomainImage:     {Code: "openai_images", Label: connectorDomainProtocolCompatLabel},
		DomainEmbedding: {Code: "openai_embeddings", Label: connectorDomainProtocolCompatLabel},
	},
	// xAI：视频为 Grok Imagine；图像与 OpenAI Images 同一适配器。
	PresetXAIOpenAIV1: {
		DomainVideo: {Code: "xai_grok_imagine", Label: "xAI · Grok Imagine"},
		DomainImage: {Code: "openai_images", Label: connectorDomainProtocolCompatLabel},
	},
	// Gemini：视频 Veo、音频语音各成原生协议。
	PresetGeminiNativeV1Beta: {
		DomainVideo: {Code: "gemini_veo", Label: "Gemini · Veo"},
		DomainAudio: {Code: "gemini_audio", Label: "Gemini · 语音"},
	},
	// 智谱 GLM：视频 CogVideoX、音频语音各成原生协议。
	PresetGLMGeneralOpenAIV1: {
		DomainVideo: {Code: "glm_cogvideox", Label: "智谱 GLM · CogVideoX"},
		DomainAudio: {Code: "glm_audio", Label: "智谱 GLM · 语音"},
	},
	// 火山方舟：视频 Seedance；图像与 OpenAI Images 同一适配器。
	PresetVolcengineArk: {
		DomainVideo: {Code: "volcengine_seedance", Label: "火山方舟 · Seedance"},
		DomainImage: {Code: "openai_images", Label: connectorDomainProtocolCompatLabel},
	},
	// 火山引擎语音：豆包语音协议。
	PresetVolcengineOpenSpeech: {
		DomainAudio: {Code: "volcengine_speech", Label: "火山引擎 · 豆包语音"},
	},
	// 通义百炼：视频万相、音频语音为原生协议；向量走 compatible-mode 的
	// OpenAI Embeddings；重排为原生 Text Rerank。
	PresetQwenDashScope: {
		DomainVideo:     {Code: "qwen_wanx", Label: "通义百炼 · 万相"},
		DomainAudio:     {Code: "qwen_audio", Label: "通义百炼 · 语音"},
		DomainEmbedding: {Code: "openai_embeddings", Label: connectorDomainProtocolCompatLabel},
		DomainRerank:    {Code: "qwen_text_rerank", Label: "通义百炼 · Text Rerank"},
	},
	// MiniMax：视频海螺、音频语音合成各成原生协议。
	PresetMiniMaxMedia: {
		DomainVideo: {Code: "minimax_hailuo", Label: "MiniMax · 海螺"},
		DomainAudio: {Code: "minimax_speech", Label: "MiniMax · 语音合成"},
	},
}

// DomainProtocolForPresetDomain 返回 preset × domain 登记的上游协议；chat 域
// 与未知组合返回 false（调用方必须 fail closed，不得按域名或协议族兜底）。
func DomainProtocolForPresetDomain(preset, domain string) (ConnectorDomainProtocol, bool) {
	domains, ok := connectorDomainProtocols[preset]
	if !ok {
		return ConnectorDomainProtocol{}, false
	}
	protocol, ok := domains[domain]
	if !ok {
		return ConnectorDomainProtocol{}, false
	}
	return protocol, true
}

// validateConnectorDomainProtocols 在包初始化时校验登记表与 connectorCombos
// 双向一致：五域（domain ≠ chat）的每个连接组合必须已登记，登记表也不得
// 出现 connectorCombos 中不存在的组合——任一缺口都是注册表数据错误，新增
// 厂商媒体 preset 时必须同步登记上游协议。
func validateConnectorDomainProtocols() {
	validateConnectorDomainProtocolsFor(connectorCombos, connectorDomainProtocols)
}

// validateConnectorDomainProtocolsFor 是校验的可注入实现（参数化负例测试
// 用）：combos 中被允许的五域组合必须恰好覆盖 registration 的全部键。
func validateConnectorDomainProtocolsFor(combos []ConnectorCombo, registration map[string]map[string]ConnectorDomainProtocol) {
	allowed := make(map[string]bool)
	fiveDomainCombos := make([]ConnectorCombo, 0, len(combos))
	for _, combo := range combos {
		if combo.Domain == DomainChat {
			continue
		}
		allowed[combo.Preset+"\x00"+combo.Domain] = true
		fiveDomainCombos = append(fiveDomainCombos, combo)
	}
	for _, combo := range fiveDomainCombos {
		protocol, ok := registration[combo.Preset][combo.Domain]
		if !ok {
			panic("connector registry: 五域连接组合 " + combo.Vendor + " × " + combo.Preset + " × " + combo.Domain + " 未登记上游协议")
		}
		if protocol.Code == "" || protocol.Label == "" {
			panic("connector registry: 上游协议登记 " + combo.Preset + " × " + combo.Domain + " 缺少 code 或 label")
		}
	}
	for preset, domains := range registration {
		for domain := range domains {
			if !allowed[preset+"\x00"+domain] {
				panic("connector registry: 上游协议登记表登记了不存在的连接组合 " + preset + " × " + domain)
			}
		}
	}
}
