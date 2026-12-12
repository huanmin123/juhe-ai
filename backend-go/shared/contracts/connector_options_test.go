// connector_options_test.go —— 连接器投影数据守护（自定义模型与模型映射
// 设计 §11.1/§304）：
//   - 矩阵覆盖：37 条允许连接组合 × 对应 domain 的默认声明每项「非空或
//     显式 no_default（带依据）」，不允许空数组含糊放行；
//   - 数据来源：矩阵模型名 ⊆ vendor 级 default_supported_models_json
//     （maintenance pgSeedProviders 的原序清单，本文件持有一份引用副本并
//     注明来源；上游「vendor 默认清单 ⊆ 可见内置目录」由 maintenance
//     provider_defaults_catalog_invariant_test.go 锁定，两级合取即
//     「矩阵 ⊆ 可见目录」）；媒体域不得出现 chat 默认名（按 vendor 逐域
//     两两不相交断言）；
//   - 投影形状：字段非空、协议族由 preset 派生、协议面按域投影、chat 域复用
//     AllowedEndpointModeCombos、五域显式空、JSON 键固定。
//
// OAuth 账户退场后连接器 = driver × preset（15 条），不再有账户类型与
// oauthType 维度，也不再投影 OAuth 托管端点。
package contracts

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// vendorSeedDefaultModels 是 maintenance pgSeedProviders 各 vendor
// DefaultSupportedModelsJSON 的引用副本（2026-11-26 核对，原序保留；
// 2026-11-30 按 Kimi账号接入设计补 moonshot 三款 K3 模型；
// 2026-12-01 协议面放宽批补 minimax 两款 M3 对话模型；
// 2026-12-12 GPT-6.3 Astra 新增批置顶 gpt-6.3-astra）。
// 上游种子调整时同步本副本；矩阵名超出本副本即破坏「默认清单迁移」来源
// 约束（设计 §11.1：一次性迁入，不新增第二来源）。
var vendorSeedDefaultModels = map[string][]string{
	VendorGPT:        {"gpt-6.3-astra", "gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-terra", "gpt-6.1-sol", "gpt-6-sol", "gpt-6-luna", "gpt-6-astra", "gpt-5.6-terra", "gpt-5.6-sol"},
	VendorXAI:        {"grok-4.7", "grok-4.6", "grok-4.5", "grok-imagine-video-1.5"},
	VendorDeepSeek:   {"deepseek-flash", "deepseek-v4.1-flash", "deepseek-v4-pro"},
	VendorAnthropic:  {"claude-opus-5-5", "claude-fable-5-1", "claude-opus-5", "claude-sonnet-5"},
	VendorGemini:     {"gemini-3.8-flash", "gemini-3.7-flash", "gemini-3.6-flash", "gemini-3.5-flash-lite"},
	VendorGLM:        {"glm-5.4", "glm-5.3", "glm-5.2", "glm-5.1", "glm-5", "glm-5-turbo", "glm-4.7-flashx", "glm-4.7-flash"},
	VendorMiniMax:    {"MiniMax-M3.1-Flash", "MiniMax-M3", "MiniMax-Hailuo-2.3", "speech-2.8-turbo"},
	VendorVolcengine: {"doubao-seedance-2-0-mini-260615", "volc.seedasr.auc"},
	VendorQwen:       {"wan2.2-t2v-plus"},
	VendorMoonshot:   {"kimi-k3.1-pro", "kimi-k3.1-pro-highspeed", "kimi-k3"},
	// 2026-12-02 通用中转批：generic 无 vendor 默认清单（六域显式 no_default）。
	VendorGeneric: {},
}

// TestConnectorOptionsMatrixCoverage 断言 45 条允许连接组合按
// (vendor, domain) 的默认声明每项「非空或显式 no_default」，并按 (preset,
// domain) 组合去重统计（OAuth 退场后每个 combo 即一条 preset×domain 组合；
// 2026-12-02 通用中转批新增 8 个 generic 组合，全部 no_default），清单输出
// 供交付报告引用。
func TestConnectorOptionsMatrixCoverage(t *testing.T) {
	combos := AllowedConnectorCombos()
	if len(combos) != 45 {
		t.Fatalf("AllowedConnectorCombos() = %d 组合, want 45（矩阵断言的前置基线）", len(combos))
	}
	noDefaults := map[string]string{}
	withDefaults := map[string]bool{}
	for _, combo := range combos {
		domains, ok := connectorVendorDomainDefaults[combo.Vendor]
		if !ok {
			t.Fatalf("组合 vendor=%s domain=%s: 默认矩阵缺少 vendor（运行期不允许兜底）", combo.Vendor, combo.Domain)
		}
		defaults, ok := domains[combo.Domain]
		if !ok {
			t.Fatalf("组合 vendor=%s domain=%s: 默认矩阵缺少该域（必须显式默认或 no_default）", combo.Vendor, combo.Domain)
		}
		hasModels := len(defaults.Models) > 0
		if hasModels == defaults.NoDefault {
			t.Fatalf("组合 vendor=%s domain=%s: Models 与 NoDefault 必须二选一（models=%d, noDefault=%v）",
				combo.Vendor, combo.Domain, len(defaults.Models), defaults.NoDefault)
		}
		key := combo.Preset + " × " + combo.Domain
		if defaults.NoDefault {
			if strings.TrimSpace(defaults.NoDefaultReason) == "" {
				t.Fatalf("组合 vendor=%s domain=%s: no_default 必须携带判定依据", combo.Vendor, combo.Domain)
			}
			noDefaults[key] = defaults.NoDefaultReason
			continue
		}
		withDefaults[key] = true
		for _, model := range defaults.Models {
			trimmed := strings.TrimSpace(model.Model)
			if trimmed == "" || trimmed != model.Model || strings.Contains(model.Model, "*") {
				t.Fatalf("组合 vendor=%s domain=%s: 默认名 %q 非法（空/首尾空白/通配）", combo.Vendor, combo.Domain, model.Model)
			}
			if model.MatchMode != ConnectorModelMatchModeExact {
				t.Fatalf("组合 vendor=%s domain=%s: 默认项 %q matchMode=%q, want exact", combo.Vendor, combo.Domain, model.Model, model.MatchMode)
			}
		}
	}
	// 45 个 (preset, domain) 组合里 20 个有默认、25 个显式 no_default
	//（2026-12-02 通用中转批新增 8 个 generic 组合，全部 no_default；数据
	// 调整时随测试同步修订）。
	if len(withDefaults) != 20 {
		t.Fatalf("有默认的 (preset, domain) 组合 = %d, want 20", len(withDefaults))
	}
	if len(noDefaults) != 25 {
		t.Fatalf("显式 no_default 的 (preset, domain) 组合 = %d, want 25（%v）", len(noDefaults), noDefaults)
	}
	t.Logf("no_default 清单（%d 项）：", len(noDefaults))
	for key, reason := range noDefaults {
		t.Logf("  %s: %s", key, reason)
	}
}

// TestConnectorOptionsDefaultsBoundedByVendorSeedLists 断言矩阵模型名全部
// 来自既有 vendor 默认清单（不 invent 目录外名字），且同一 vendor 各域的
// 默认集合两两不相交（跨域混装清单不得原样塞进每个域——媒体域不得出现
// chat 默认名，反向同理）。
func TestConnectorOptionsDefaultsBoundedByVendorSeedLists(t *testing.T) {
	for vendor, domains := range connectorVendorDomainDefaults {
		seed := vendorSeedDefaultModels[vendor]
		if seed == nil {
			t.Fatalf("vendor %s 在引用副本中缺失（pgSeedProviders 与测试副本不同步）", vendor)
		}
		seen := map[string]string{}
		for domain, defaults := range domains {
			for _, model := range defaults.Models {
				if !slices.Contains(seed, model.Model) {
					t.Fatalf("vendor=%s domain=%s: 默认名 %q 不在 vendor 默认清单（来源约束破坏）", vendor, domain, model.Model)
				}
				if owner, conflict := seen[model.Model]; conflict {
					t.Fatalf("vendor=%s: 模型 %q 同时出现在 %s 与 %s 两个域（归域混装）", vendor, model.Model, owner, domain)
				}
				seen[model.Model] = domain
			}
		}
	}
}

// TestConnectorOptionsRecordShape 断言连接器清单的投影形状：数量、显示名、
// 凭据字段、协议族、默认 Base URL 与域排序。
func TestConnectorOptionsRecordShape(t *testing.T) {
	options := connectorOptions()
	if len(options) != 23 {
		t.Fatalf("连接器数 = %d, want 23（45 组合按 driver × preset 分组）", len(options))
	}
	seen := map[string]bool{}
	for _, record := range connectorOptionRecords {
		option := record.ConnectorOption
		if seen[option.ConnectorID] {
			t.Fatalf("connectorId 重复：%s", option.ConnectorID)
		}
		seen[option.ConnectorID] = true
		if strings.TrimSpace(option.DisplayName) == "" {
			t.Fatalf("connectorId=%s: displayName 为空", option.ConnectorID)
		}
		if len(option.Domains) == 0 || !slices.IsSorted(option.Domains) {
			t.Fatalf("connectorId=%s: domains 必须非空且升序（%v）", option.ConnectorID, option.Domains)
		}
		if option.VendorCode == "" || option.DriverCode == "" || option.ProtocolFamily == "" {
			t.Fatalf("connectorId=%s: 身份一等字段缺失（vendor=%q driver=%q protocolFamily=%q）",
				option.ConnectorID, option.VendorCode, option.DriverCode, option.ProtocolFamily)
		}
		if option.ProtocolProfileID == "" || !HasConnectionPreset(option.ProtocolProfileID) {
			t.Fatalf("connectorId=%s: protocolProfileId %q 未注册", option.ConnectorID, option.ProtocolProfileID)
		}
		if wantFamily, ok := ProtocolFamilyForPreset(option.ProtocolProfileID); !ok || option.ProtocolFamily != wantFamily {
			t.Fatalf("connectorId=%s: protocolFamily = %q, want %q（由 preset 派生）",
				option.ConnectorID, option.ProtocolFamily, wantFamily)
		}
		if option.ProtocolSurfaceCode != nil && *option.ProtocolSurfaceCode == "" {
			t.Fatalf("connectorId=%s: protocolSurfaceCode 不得为空串（纯媒体必须为 null）", option.ConnectorID)
		}
		if strings.TrimSpace(option.DefaultBaseURL) == "" && option.VendorCode != VendorGeneric {
			t.Fatalf("connectorId=%s: defaultBaseUrl 为空（真实厂商 preset 均有注册值）", option.ConnectorID)
		}
		if len(option.CredentialFields) == 0 {
			t.Fatalf("connectorId=%s: credentialFields 为空", option.ConnectorID)
		}
		for _, field := range option.CredentialFields {
			if field.Key == "" || field.Label == "" {
				t.Fatalf("connectorId=%s: 凭据字段键/标签为空（%+v）", option.ConnectorID, field)
			}
			if field.InputType != ConnectorCredentialInputText &&
				field.InputType != ConnectorCredentialInputPassword {
				t.Fatalf("connectorId=%s: 凭据字段 %q inputType 非法（%q）", option.ConnectorID, field.Key, field.InputType)
			}
		}
	}

	// 凭据字段按连接器区分：volcengine_ark 只有 api_key；openspeech 额外要求
	// 单值 speech_token（新版语音控制台 API Key）；退役的 speech_appid 不得
	// 再出现在任何连接器投影中。
	ark := connectorOptionByID(t, options, "volcengine.volcengine_ark")
	if keys := credentialFieldKeys(ark); !slices.Equal(keys, []string{"api_key"}) {
		t.Fatalf("volcengine_ark 凭据字段 = %v, want [api_key]", keys)
	}
	// Kimi 两档只注册 API Key 凭据，显示名与默认 Base URL 按接入设计投影。
	for _, testCase := range []struct {
		connectorID string
		displayName string
		baseURL     string
		family      string
	}{
		{"moonshot.moonshot_openai_v1", "Kimi · Chat Completions / Responses", "https://api.moonshot.cn/v1", "openai"},
		{"moonshot.moonshot_anthropic_v1", "Kimi · Messages", "https://api.moonshot.cn/anthropic/v1", "anthropic"},
	} {
		option := connectorOptionByID(t, options, testCase.connectorID)
		if option.DisplayName != testCase.displayName {
			t.Fatalf("connectorId=%s: displayName = %q, want %q", testCase.connectorID, option.DisplayName, testCase.displayName)
		}
		if option.DefaultBaseURL != testCase.baseURL {
			t.Fatalf("connectorId=%s: defaultBaseUrl = %q, want %q", testCase.connectorID, option.DefaultBaseURL, testCase.baseURL)
		}
		if option.ProtocolFamily != testCase.family {
			t.Fatalf("connectorId=%s: protocolFamily = %q, want %q", testCase.connectorID, option.ProtocolFamily, testCase.family)
		}
		if keys := credentialFieldKeys(option); !slices.Equal(keys, []string{"api_key"}) {
			t.Fatalf("connectorId=%s: 凭据字段 = %v, want [api_key]", testCase.connectorID, keys)
		}
	}
	openSpeech := connectorOptionByID(t, options, "volcengine.volcengine_openspeech")
	if keys := credentialFieldKeys(openSpeech); !slices.Equal(keys, []string{"api_key", "speech_token"}) {
		t.Fatalf("volcengine_openspeech 凭据字段 = %v, want [api_key speech_token]", keys)
	}
	if token := credentialFieldByKey(t, openSpeech, "speech_token"); !token.Required || !token.Sensitive {
		t.Fatalf("speech_token 必须必填且敏感：%+v", token)
	}
	for _, option := range options {
		if slices.Contains(credentialFieldKeys(option), "speech_appid") {
			t.Fatalf("connectorId=%s: 退役字段 speech_appid 不得出现在投影中", option.ConnectorID)
		}
	}
}

// TestConnectorOptionsDomainFilterAndModes 断言域过滤、chat 域 mode 复用
// AllowedEndpointModeCombos 与五域显式空数组。
func TestConnectorOptionsDomainFilterAndModes(t *testing.T) {
	chat := ConnectorOptionsForDomain(DomainChat)
	// chat 连接器：23 个连接器中除 minimax_media 与 volcengine_openspeech
	//（纯媒体）外全部支持 chat（2026-12-02 通用中转批三个 generic 档均为
	// chat 连接器）。
	if len(chat) != 21 {
		t.Fatalf("chat 域连接器数 = %d, want 21", len(chat))
	}
	for _, option := range chat {
		if len(option.EndpointModeCombos) == 0 {
			t.Fatalf("connectorId=%s: chat 域 endpointModeCombos 为空", option.ConnectorID)
		}
		want := AllowedModes(DomainChat, option.ProtocolProfileID)
		if !slices.Equal(option.EndpointModeCombos, want) {
			t.Fatalf("connectorId=%s: chat modes = %v, want AllowedModes %v", option.ConnectorID, option.EndpointModeCombos, want)
		}
		if slices.Contains(option.EndpointModeCombos, ModeEmbeddingsJSON) || slices.Contains(option.EndpointModeCombos, ModeRerankJSON) {
			t.Fatalf("connectorId=%s: chat 域出现 embedding/rerank mode", option.ConnectorID)
		}
		wantFaces := ProtocolFacesForPresetDomain(option.ProtocolProfileID, DomainChat)
		if len(wantFaces) == 0 || !slices.Equal(option.ProtocolFaces, wantFaces) {
			t.Fatalf("connectorId=%s: protocolFaces = %v, want 面声明表 %v", option.ConnectorID, option.ProtocolFaces, wantFaces)
		}
	}
	// xai 在后补 xAI 取证批随官方 xai-sdk-ts 的 Responses API 覆盖回四值；
	// deepseek_openai 已按官方文档放宽 Responses（2026-12-01），同为四值。
	xaiChat := connectorOptionByID(t, chat, "xai.xai_openai_v1")
	if !slices.Equal(xaiChat.EndpointModeCombos, []string{ModeChatJSON, ModeChatSSE, ModeResponsesJSON, ModeResponsesSSE}) {
		t.Fatalf("xai chat modes = %v, want chat+responses 四值", xaiChat.EndpointModeCombos)
	}
	deepseekOpenAIChat := connectorOptionByID(t, chat, "deepseek.deepseek_openai_v1")
	if !slices.Equal(deepseekOpenAIChat.EndpointModeCombos, deepseekOpenAIVocabulary) {
		t.Fatalf("deepseek OpenAI chat modes = %v, want 官方放宽后 %v", deepseekOpenAIChat.EndpointModeCombos, deepseekOpenAIVocabulary)
	}

	// 五域显式空数组（不展开 mode），协议面为单元素域名面。
	for _, domain := range []string{DomainVideo, DomainAudio, DomainImage, DomainEmbedding, DomainRerank} {
		for _, option := range ConnectorOptionsForDomain(domain) {
			if len(option.EndpointModeCombos) != 0 {
				t.Fatalf("domain=%s connectorId=%s: 五域必须显式空 modes（%v）", domain, option.ConnectorID, option.EndpointModeCombos)
			}
			if option.EndpointModeCombos == nil {
				t.Fatalf("domain=%s connectorId=%s: endpointModeCombos 必须是空数组而非 null", domain, option.ConnectorID)
			}
			wantFaces := ProtocolFacesForPresetDomain(option.ProtocolProfileID, domain)
			if len(wantFaces) != 1 || !slices.Equal(option.ProtocolFaces, wantFaces) {
				t.Fatalf("domain=%s connectorId=%s: protocolFaces = %v, want 单元素域名面 %v",
					domain, option.ConnectorID, option.ProtocolFaces, wantFaces)
			}
		}
	}

	// 域成员抽查：embedding 为 gpt / qwen / generic；rerank 为 qwen / generic
	//（2026-12-02 通用中转批 generic_openai 承接六域）。
	embedding := ConnectorOptionsForDomain(DomainEmbedding)
	if len(embedding) != 3 {
		t.Fatalf("embedding 域连接器数 = %d, want 3", len(embedding))
	}
	for _, option := range embedding {
		if option.ConnectorID != "gpt.gpt_openai_v1" && option.ConnectorID != "qwen.qwen_dashscope" && option.ConnectorID != "generic.generic_openai_v1" {
			t.Fatalf("embedding 域出现意外连接器：%s", option.ConnectorID)
		}
	}
	rerank := ConnectorOptionsForDomain(DomainRerank)
	if len(rerank) != 2 || !slices.Equal(rerankIDs(rerank), []string{"generic.generic_openai_v1", "qwen.qwen_dashscope"}) {
		t.Fatalf("rerank 域连接器 = %v, want [generic.generic_openai_v1 qwen.qwen_dashscope]", rerankIDs(rerank))
	}

	// 默认矩阵抽查：gpt chat 10 条（原序）、xai video 单条、minimax video、
	// volcengine audio、qwen chat 显式无默认。
	gptChat := connectorOptionByID(t, chat, "gpt.gpt_openai_v1")
	if len(gptChat.DefaultSupportedModels) != 10 || gptChat.DefaultSupportedModels[0].Model != "gpt-6.3-astra" {
		t.Fatalf("gpt chat 默认 = %v", gptChat.DefaultSupportedModels)
	}
	video := ConnectorOptionsForDomain(DomainVideo)
	xaiVideo := connectorOptionByID(t, video, "xai.xai_openai_v1")
	if len(xaiVideo.DefaultSupportedModels) != 1 || xaiVideo.DefaultSupportedModels[0].Model != "grok-imagine-video-1.5" {
		t.Fatalf("xai video 默认 = %v", xaiVideo.DefaultSupportedModels)
	}
	minimaxVideo := connectorOptionByID(t, video, "minimax.minimax_media")
	if len(minimaxVideo.DefaultSupportedModels) != 1 || minimaxVideo.DefaultSupportedModels[0].Model != "MiniMax-Hailuo-2.3" {
		t.Fatalf("minimax video 默认 = %v（保留原始大小写）", minimaxVideo.DefaultSupportedModels)
	}
	audio := ConnectorOptionsForDomain(DomainAudio)
	volcAudio := connectorOptionByID(t, audio, "volcengine.volcengine_openspeech")
	if len(volcAudio.DefaultSupportedModels) != 1 || volcAudio.DefaultSupportedModels[0].Model != "volc.seedasr.auc" {
		t.Fatalf("volcengine openspeech audio 默认 = %v", volcAudio.DefaultSupportedModels)
	}
	qwenChat := connectorOptionByID(t, chat, "qwen.qwen_dashscope")
	if len(qwenChat.DefaultSupportedModels) != 0 {
		t.Fatalf("qwen chat 默认应为显式 no_default（空数组）：%v", qwenChat.DefaultSupportedModels)
	}
	if qwenChat.DefaultSupportedModels == nil {
		t.Fatal("qwen chat no_default 的 defaultSupportedModels 必须是空数组而非 null")
	}

	// Kimi（moonshot）两个接入档：chat 默认三款 K3 模型、OpenAI 面 4 个 mode、
	// Anthropic 面 2 个 mode，默认档案为 OpenAI 面。
	moonshotOpenAI := connectorOptionByID(t, chat, "moonshot.moonshot_openai_v1")
	if len(moonshotOpenAI.DefaultSupportedModels) != 3 || moonshotOpenAI.DefaultSupportedModels[0].Model != "kimi-k3.1-pro" {
		t.Fatalf("moonshot OpenAI chat 默认 = %v", moonshotOpenAI.DefaultSupportedModels)
	}
	if !slices.Equal(moonshotOpenAI.EndpointModeCombos, moonshotOpenAIVocabulary) {
		t.Fatalf("moonshot OpenAI chat modes = %v, want %v", moonshotOpenAI.EndpointModeCombos, moonshotOpenAIVocabulary)
	}
	if !moonshotOpenAI.DefaultProtocolProfile {
		t.Fatalf("moonshot 默认协议档案应为 moonshot_openai_v1：%+v", moonshotOpenAI)
	}
	moonshotAnthropic := connectorOptionByID(t, chat, "moonshot.moonshot_anthropic_v1")
	if !slices.Equal(moonshotAnthropic.EndpointModeCombos, moonshotAnthropicVocabulary) {
		t.Fatalf("moonshot Anthropic chat modes = %v, want %v", moonshotAnthropic.EndpointModeCombos, moonshotAnthropicVocabulary)
	}
	if moonshotAnthropic.DefaultProtocolProfile {
		t.Fatalf("moonshot Anthropic 档不得标记为默认档案：%+v", moonshotAnthropic)
	}

	// 未知域返回空切片（HTTP 层 400 的契约前置）。
	if unknown := ConnectorOptionsForDomain("agent"); len(unknown) != 0 {
		t.Fatalf("未知域应返回空切片：%v", unknown)
	}
	if !IsValidConnectorDomain(DomainChat) || IsValidConnectorDomain("") || IsValidConnectorDomain("agents") {
		t.Fatalf("IsValidConnectorDomain 域判定不符")
	}
}

// TestConnectorOptionsProtocolFacesProjection 锁定 connector-options 的
// protocolFaces 投影与面级显示名：chat 域按 preset 面声明表返回（顺序即
// 下拉顺序），五域（含纯媒体 preset）投影单元素域名面；显示名以协议面为
// 词汇，不再出现「OpenAI v1 / OpenAI 兼容 / 原生 v1beta」等旧协议名。
func TestConnectorOptionsProtocolFacesProjection(t *testing.T) {
	chat := ConnectorOptionsForDomain(DomainChat)
	cases := []struct {
		connectorID string
		displayName string
		faces       []ProtocolFace
	}{
		{"gpt.gpt_openai_v1", "GPT · Chat Completions / Responses", []ProtocolFace{
			{Code: ProtocolFaceChatCompletions, Label: "Chat Completions"},
			{Code: ProtocolFaceResponses, Label: "Responses"},
		}},
		{"xai.xai_openai_v1", "xAI / Grok · Chat Completions / Responses", []ProtocolFace{
			{Code: ProtocolFaceChatCompletions, Label: "Chat Completions"},
			{Code: ProtocolFaceResponses, Label: "Responses"},
		}},
		{"deepseek.deepseek_openai_v1", "DeepSeek · Chat Completions / Responses", []ProtocolFace{
			{Code: ProtocolFaceChatCompletions, Label: "Chat Completions"},
			{Code: ProtocolFaceResponses, Label: "Responses"},
		}},
		{"deepseek.deepseek_anthropic_v1", "DeepSeek · Messages", []ProtocolFace{
			{Code: ProtocolFaceMessages, Label: "Messages"},
		}},
		{"anthropic.anthropic_v1", "Anthropic · Messages", []ProtocolFace{
			{Code: ProtocolFaceMessages, Label: "Messages"},
		}},
		// 2026-12-01 放宽批：官方 OpenAI SDK 兼容层（Bearer）。
		{"anthropic.anthropic_openai_v1", "Anthropic · Chat Completions", []ProtocolFace{
			{Code: ProtocolFaceChatCompletions, Label: "Chat Completions"},
		}},
		{"gemini.gemini_openai_chat_v1beta", "Gemini · Chat Completions", []ProtocolFace{
			{Code: ProtocolFaceChatCompletions, Label: "Chat Completions"},
		}},
		{"gemini.gemini_native_v1beta", "Gemini · Gemini GenerateContent", []ProtocolFace{
			{Code: ProtocolFaceGenerateContent, Label: "Gemini GenerateContent"},
		}},
		{"glm.glm_general_openai_v1", "智谱 GLM · Chat Completions / Responses", []ProtocolFace{
			{Code: ProtocolFaceChatCompletions, Label: "Chat Completions"},
			{Code: ProtocolFaceResponses, Label: "Responses"},
		}},
		{"glm.glm_coding_anthropic_v1", "智谱 GLM · Messages", []ProtocolFace{
			{Code: ProtocolFaceMessages, Label: "Messages"},
		}},
		{"volcengine.volcengine_ark", "火山方舟 · Chat Completions / Responses", []ProtocolFace{
			{Code: ProtocolFaceChatCompletions, Label: "Chat Completions"},
			{Code: ProtocolFaceResponses, Label: "Responses"},
		}},
		// 2026-12-01 放宽批：方舟 Anthropic 兼容 Messages 档（含 count_tokens）。
		{"volcengine.volcengine_anthropic_v1", "火山方舟 · Messages", []ProtocolFace{
			{Code: ProtocolFaceMessages, Label: "Messages"},
		}},
		{"qwen.qwen_dashscope", "通义百炼 · Chat Completions / Responses", []ProtocolFace{
			{Code: ProtocolFaceChatCompletions, Label: "Chat Completions"},
			{Code: ProtocolFaceResponses, Label: "Responses"},
		}},
		// 2026-12-01 放宽批：百炼 Anthropic 兼容 Messages 档。
		{"qwen.qwen_anthropic_v1", "通义百炼 · Messages", []ProtocolFace{
			{Code: ProtocolFaceMessages, Label: "Messages"},
		}},
		// 2026-12-01 放宽批：minimax 对话域两档（api.minimax.cn）。
		{"minimax.minimax_openai_v1", "MiniMax · Chat Completions / Responses", []ProtocolFace{
			{Code: ProtocolFaceChatCompletions, Label: "Chat Completions"},
			{Code: ProtocolFaceResponses, Label: "Responses"},
		}},
		{"minimax.minimax_anthropic_v1", "MiniMax · Messages", []ProtocolFace{
			{Code: ProtocolFaceMessages, Label: "Messages"},
		}},
		{"moonshot.moonshot_openai_v1", "Kimi · Chat Completions / Responses", []ProtocolFace{
			{Code: ProtocolFaceChatCompletions, Label: "Chat Completions"},
			{Code: ProtocolFaceResponses, Label: "Responses"},
		}},
		{"moonshot.moonshot_anthropic_v1", "Kimi · Messages", []ProtocolFace{
			{Code: ProtocolFaceMessages, Label: "Messages"},
		}},
		// 2026-12-02 通用中转批：三个协议族档，档案名只含协议面。
		{"generic.generic_openai_v1", "通用中转 · Chat Completions / Responses", []ProtocolFace{
			{Code: ProtocolFaceChatCompletions, Label: "Chat Completions"},
			{Code: ProtocolFaceResponses, Label: "Responses"},
		}},
		{"generic.generic_anthropic_v1", "通用中转 · Messages", []ProtocolFace{
			{Code: ProtocolFaceMessages, Label: "Messages"},
		}},
		{"generic.generic_gemini_v1beta", "通用中转 · Gemini GenerateContent", []ProtocolFace{
			{Code: ProtocolFaceGenerateContent, Label: "Gemini GenerateContent"},
		}},
	}
	for _, tc := range cases {
		option := connectorOptionByID(t, chat, tc.connectorID)
		if !slices.Equal(option.ProtocolFaces, tc.faces) {
			t.Errorf("connectorId=%s: protocolFaces = %v, want %v", tc.connectorID, option.ProtocolFaces, tc.faces)
		}
		if option.DisplayName != tc.displayName {
			t.Errorf("connectorId=%s: displayName = %q, want %q", tc.connectorID, option.DisplayName, tc.displayName)
		}
	}

	// 五域单元素域名面：纯媒体 preset 与文本 preset 同口径。
	domainCases := []struct {
		domain      string
		connectorID string
		face        ProtocolFace
	}{
		{DomainVideo, "minimax.minimax_media", ProtocolFace{Code: DomainVideo, Label: "视频"}},
		{DomainAudio, "minimax.minimax_media", ProtocolFace{Code: DomainAudio, Label: "音频"}},
		{DomainVideo, "xai.xai_openai_v1", ProtocolFace{Code: DomainVideo, Label: "视频"}},
		{DomainImage, "volcengine.volcengine_ark", ProtocolFace{Code: DomainImage, Label: "图像"}},
		{DomainEmbedding, "gpt.gpt_openai_v1", ProtocolFace{Code: DomainEmbedding, Label: "向量"}},
		{DomainRerank, "qwen.qwen_dashscope", ProtocolFace{Code: DomainRerank, Label: "重排"}},
		{DomainVideo, "generic.generic_openai_v1", ProtocolFace{Code: DomainVideo, Label: "视频"}},
		{DomainAudio, "generic.generic_openai_v1", ProtocolFace{Code: DomainAudio, Label: "音频"}},
		{DomainImage, "generic.generic_openai_v1", ProtocolFace{Code: DomainImage, Label: "图像"}},
		{DomainEmbedding, "generic.generic_openai_v1", ProtocolFace{Code: DomainEmbedding, Label: "向量"}},
		{DomainRerank, "generic.generic_openai_v1", ProtocolFace{Code: DomainRerank, Label: "重排"}},
	}
	for _, tc := range domainCases {
		option := connectorOptionByID(t, ConnectorOptionsForDomain(tc.domain), tc.connectorID)
		if !slices.Equal(option.ProtocolFaces, []ProtocolFace{tc.face}) {
			t.Errorf("domain=%s connectorId=%s: protocolFaces = %v, want [%+v]",
				tc.domain, tc.connectorID, option.ProtocolFaces, tc.face)
		}
	}
}

// TestConnectorOptionsJSONFixedFields 断言投影载荷键集固定（§304 十字段）
// 且不出现内部注册表对象字段或已退役的账户类型/OAuth 字段。
func TestConnectorOptionsJSONFixedFields(t *testing.T) {
	options := ConnectorOptionsForDomain(DomainChat)
	raw, err := json.Marshal(options)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	wantKeys := []string{
		"connectorId", "displayName", "domains", "vendorCode", "driverCode",
		"protocolFamily", "protocolProfileId", "defaultProtocolProfile",
		"protocolSurfaceCode", "protocolFaces", "credentialFields", "defaultBaseUrl",
		"defaultSupportedModels", "endpointModeCombos",
	}
	internalLeak := []string{
		"vocabulary", "operationTemplates", "allowedBasePathSuffixes", "credentialSchema",
		"urlBuilderKey", "surface", "authStrategyKey",
		// OAuth 账户退场后不得再出现的旧投影键。
		"accountType", "oauthType", "providerProtocolProfileId", "oauth", "oauthAccessTokenExpiresAt",
	}
	for index, item := range items {
		if len(item) != len(wantKeys) {
			t.Fatalf("item %d 键数 = %d, want %d（%v）", index, len(item), len(wantKeys), item)
		}
		for _, key := range wantKeys {
			if _, ok := item[key]; !ok {
				t.Fatalf("item %d 缺少固定键 %q", index, key)
			}
		}
	}
	for _, key := range internalLeak {
		if strings.Contains(string(raw), `"`+key+`"`) {
			t.Fatalf("投影载荷泄漏内部或已退役字段 %q", key)
		}
	}
	// 纯媒体 preset 的 protocolSurfaceCode 必须是 JSON null，不是空串。
	media := connectorOptionByID(t, ConnectorOptionsForDomain(DomainAudio), "volcengine.volcengine_openspeech")
	rawMedia, err := json.Marshal(media)
	if err != nil {
		t.Fatalf("marshal media: %v", err)
	}
	var decodedMedia map[string]any
	if err := json.Unmarshal(rawMedia, &decodedMedia); err != nil {
		t.Fatalf("unmarshal media: %v", err)
	}
	if value, present := decodedMedia["protocolSurfaceCode"]; !present || value != nil {
		t.Fatalf("纯媒体连接器 protocolSurfaceCode 必须为 JSON null：%v", decodedMedia["protocolSurfaceCode"])
	}
	if decodedMedia["protocolFamily"] != "media" ||
		decodedMedia["protocolProfileId"] != PresetVolcengineOpenSpeech ||
		decodedMedia["vendorCode"] != VendorVolcengine {
		t.Fatalf("媒体连接器身份字段投影不符：%v", decodedMedia)
	}
	// 2026-12-02 五域协议选择：chat 域不得携带 domainProtocol；五域每项固定
	// 15 键（既有 14 键 + domainProtocol），值为恰好 {code, label} 两键对象。
	for index, item := range items {
		if _, present := item["domainProtocol"]; present {
			t.Fatalf("chat 域 item %d（%v）不得携带 domainProtocol", index, item["connectorId"])
		}
	}
	wantDomainKeys := append(append([]string{}, wantKeys...), "domainProtocol")
	for _, domain := range []string{DomainVideo, DomainAudio, DomainImage, DomainEmbedding, DomainRerank} {
		rawDomain, err := json.Marshal(ConnectorOptionsForDomain(domain))
		if err != nil {
			t.Fatalf("marshal domain=%s: %v", domain, err)
		}
		var domainItems []map[string]any
		if err := json.Unmarshal(rawDomain, &domainItems); err != nil {
			t.Fatalf("unmarshal domain=%s: %v", domain, err)
		}
		if len(domainItems) == 0 {
			t.Fatalf("domain=%s: 投影为空", domain)
		}
		for index, item := range domainItems {
			if len(item) != len(wantDomainKeys) {
				t.Fatalf("domain=%s item %d 键数 = %d, want %d（%v）", domain, index, len(item), len(wantDomainKeys), item)
			}
			for _, key := range wantDomainKeys {
				if _, ok := item[key]; !ok {
					t.Fatalf("domain=%s item %d 缺少固定键 %q", domain, index, key)
				}
			}
			protocol, ok := item["domainProtocol"].(map[string]any)
			if !ok {
				t.Fatalf("domain=%s item %d: domainProtocol 不是对象（%v）", domain, index, item["domainProtocol"])
			}
			if len(protocol) != 2 {
				t.Fatalf("domain=%s item %d: domainProtocol 键数 = %d, want 2（%v）", domain, index, len(protocol), protocol)
			}
			code, _ := protocol["code"].(string)
			label, _ := protocol["label"].(string)
			if code == "" || label == "" {
				t.Fatalf("domain=%s item %d: domainProtocol code/label 为空（%v）", domain, index, protocol)
			}
		}
	}
	// 稳定排序：两次调用逐字节一致。
	again, err := json.Marshal(ConnectorOptionsForDomain(DomainChat))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(raw) != string(again) {
		t.Fatalf("投影输出不稳定（两次调用不一致）")
	}
}

// TestConnectorOptionsDomainProtocolProjection 逐行锁定五域 domainProtocol
// 投影（2026-12-02 五域协议选择）：覆盖全部连接档案与登记表，验证同协议多
// 档案同值（gpt ≡ generic、图像四家、通义百炼向量）与按域 code 去重计数；
// chat 域与全量形状守护不携带该字段；返回副本不污染登记表。
func TestConnectorOptionsDomainProtocolProjection(t *testing.T) {
	type wantProtocol struct{ code, label string }
	const compat = connectorDomainProtocolCompatLabel
	domainCases := []struct {
		domain    string
		wantRows  map[string]wantProtocol
		wantCodes int
	}{
		{
			domain: DomainVideo,
			wantRows: map[string]wantProtocol{
				"gpt.gpt_openai_v1":           {code: "openai_videos", label: compat},
				"generic.generic_openai_v1":   {code: "openai_videos", label: compat},
				"xai.xai_openai_v1":           {code: "xai_grok_imagine", label: "xAI · Grok Imagine"},
				"volcengine.volcengine_ark":   {code: "volcengine_seedance", label: "火山方舟 · Seedance"},
				"qwen.qwen_dashscope":         {code: "qwen_wanx", label: "通义百炼 · 万相"},
				"gemini.gemini_native_v1beta": {code: "gemini_veo", label: "Gemini · Veo"},
				"glm.glm_general_openai_v1":   {code: "glm_cogvideox", label: "智谱 GLM · CogVideoX"},
				"minimax.minimax_media":       {code: "minimax_hailuo", label: "MiniMax · 海螺"},
			},
			wantCodes: 7,
		},
		{
			domain: DomainAudio,
			wantRows: map[string]wantProtocol{
				"gpt.gpt_openai_v1":                {code: "openai_audio", label: compat},
				"generic.generic_openai_v1":        {code: "openai_audio", label: compat},
				"volcengine.volcengine_openspeech": {code: "volcengine_speech", label: "火山引擎 · 豆包语音"},
				"qwen.qwen_dashscope":              {code: "qwen_audio", label: "通义百炼 · 语音"},
				"gemini.gemini_native_v1beta":      {code: "gemini_audio", label: "Gemini · 语音"},
				"glm.glm_general_openai_v1":        {code: "glm_audio", label: "智谱 GLM · 语音"},
				"minimax.minimax_media":            {code: "minimax_speech", label: "MiniMax · 语音合成"},
			},
			wantCodes: 6,
		},
		{
			domain: DomainImage,
			wantRows: map[string]wantProtocol{
				"gpt.gpt_openai_v1":         {code: "openai_images", label: compat},
				"generic.generic_openai_v1": {code: "openai_images", label: compat},
				"xai.xai_openai_v1":         {code: "openai_images", label: compat},
				"volcengine.volcengine_ark": {code: "openai_images", label: compat},
			},
			wantCodes: 1,
		},
		{
			domain: DomainEmbedding,
			wantRows: map[string]wantProtocol{
				"gpt.gpt_openai_v1":         {code: "openai_embeddings", label: compat},
				"generic.generic_openai_v1": {code: "openai_embeddings", label: compat},
				"qwen.qwen_dashscope":       {code: "openai_embeddings", label: compat},
			},
			wantCodes: 1,
		},
		{
			domain: DomainRerank,
			wantRows: map[string]wantProtocol{
				"generic.generic_openai_v1": {code: "openai_rerank", label: compat},
				"qwen.qwen_dashscope":       {code: "qwen_text_rerank", label: "通义百炼 · Text Rerank"},
			},
			wantCodes: 2,
		},
	}
	for _, testCase := range domainCases {
		options := ConnectorOptionsForDomain(testCase.domain)
		if len(options) != len(testCase.wantRows) {
			t.Fatalf("domain=%s 连接器数 = %d, want %d", testCase.domain, len(options), len(testCase.wantRows))
		}
		seenIDs := make(map[string]bool, len(options))
		codes := map[string]bool{}
		for _, option := range options {
			want, ok := testCase.wantRows[option.ConnectorID]
			if !ok {
				t.Fatalf("domain=%s 出现未登记期望的连接器 %s", testCase.domain, option.ConnectorID)
			}
			seenIDs[option.ConnectorID] = true
			if option.DomainProtocol == nil {
				t.Fatalf("domain=%s connectorId=%s: 缺少 domainProtocol", testCase.domain, option.ConnectorID)
			}
			if option.DomainProtocol.Code != want.code || option.DomainProtocol.Label != want.label {
				t.Fatalf("domain=%s connectorId=%s: domainProtocol = %+v, want {%s %s}",
					testCase.domain, option.ConnectorID, *option.DomainProtocol, want.code, want.label)
			}
			codes[want.code] = true
			// 投影返回独立副本：调用方修改不得污染登记表。
			option.DomainProtocol.Code = "mutated"
			again, ok := DomainProtocolForPresetDomain(option.ProtocolProfileID, testCase.domain)
			if !ok || again.Code != want.code {
				t.Fatalf("domain=%s connectorId=%s: 修改投影污染了登记表（%+v/%v）",
					testCase.domain, option.ConnectorID, again, ok)
			}
		}
		for connectorID := range testCase.wantRows {
			if !seenIDs[connectorID] {
				t.Fatalf("domain=%s 缺少连接器 %s", testCase.domain, connectorID)
			}
		}
		if len(codes) != testCase.wantCodes {
			t.Fatalf("domain=%s 协议 code 去重计数 = %d, want %d（%v）", testCase.domain, len(codes), testCase.wantCodes, codes)
		}
	}
	// chat 域与全量形状守护不携带上游协议。
	for _, option := range ConnectorOptionsForDomain(DomainChat) {
		if option.DomainProtocol != nil {
			t.Fatalf("chat 域 connectorId=%s 不得携带 domainProtocol", option.ConnectorID)
		}
	}
	for _, option := range connectorOptions() {
		if option.DomainProtocol != nil {
			t.Fatalf("全量形状 connectorId=%s 不得携带 domainProtocol", option.ConnectorID)
		}
	}
	// chat 域与未登记组合 fail closed。
	if protocol, ok := DomainProtocolForPresetDomain(PresetGPTOpenAIV1, DomainChat); ok {
		t.Fatalf("chat 域不应有上游协议登记：%+v", protocol)
	}
	if protocol, ok := DomainProtocolForPresetDomain("no-such-preset", DomainVideo); ok {
		t.Fatalf("未知 preset 应 fail closed：%+v", protocol)
	}
	if protocol, ok := DomainProtocolForPresetDomain(PresetGPTOpenAIV1, DomainRerank); ok {
		t.Fatalf("未登记的 preset × domain 应 fail closed：%+v", protocol)
	}
}

// TestValidateConnectorDomainProtocols 锁定五域上游协议登记的初始化守护：
// 五域组合漏登记、登记组合不存在或 code/label 为空都必须在包初始化 panic；
// chat 域组合不要求登记。
func TestValidateConnectorDomainProtocols(t *testing.T) {
	videoCombo := ConnectorCombo{Vendor: VendorGPT, Driver: DriverGPT, Preset: PresetGPTOpenAIV1, Domain: DomainVideo}
	chatCombo := ConnectorCombo{Vendor: VendorGPT, Driver: DriverGPT, Preset: PresetGPTOpenAIV1, Domain: DomainChat}
	registration := func(protocol ConnectorDomainProtocol) map[string]map[string]ConnectorDomainProtocol {
		return map[string]map[string]ConnectorDomainProtocol{
			PresetGPTOpenAIV1: {DomainVideo: protocol},
		}
	}
	valid := registration(ConnectorDomainProtocol{Code: "openai_videos", Label: connectorDomainProtocolCompatLabel})
	expectPanic := func(t *testing.T, name string, fn func()) {
		t.Helper()
		defer func() {
			if recovered := recover(); recovered == nil {
				t.Fatalf("%s: 期望 panic，实际正常返回", name)
			}
		}()
		fn()
	}

	validateConnectorDomainProtocolsFor([]ConnectorCombo{videoCombo}, valid)
	validateConnectorDomainProtocolsFor([]ConnectorCombo{chatCombo}, nil)
	expectPanic(t, "五域组合漏登记", func() {
		validateConnectorDomainProtocolsFor([]ConnectorCombo{videoCombo}, nil)
	})
	expectPanic(t, "登记了不存在的组合", func() {
		validateConnectorDomainProtocolsFor([]ConnectorCombo{chatCombo}, valid)
	})
	expectPanic(t, "code 为空", func() {
		validateConnectorDomainProtocolsFor([]ConnectorCombo{videoCombo},
			registration(ConnectorDomainProtocol{Label: connectorDomainProtocolCompatLabel}))
	})
	expectPanic(t, "label 为空", func() {
		validateConnectorDomainProtocolsFor([]ConnectorCombo{videoCombo},
			registration(ConnectorDomainProtocol{Code: "openai_videos"}))
	})
}

func connectorOptionByID(t *testing.T, options []ConnectorOption, id string) ConnectorOption {
	t.Helper()
	for _, option := range options {
		if option.ConnectorID == id {
			return option
		}
	}
	t.Fatalf("连接器 %s 不在清单中", id)
	return ConnectorOption{}
}

func credentialFieldKeys(option ConnectorOption) []string {
	keys := make([]string, 0, len(option.CredentialFields))
	for _, field := range option.CredentialFields {
		keys = append(keys, field.Key)
	}
	return keys
}

func credentialFieldByKey(t *testing.T, option ConnectorOption, key string) ConnectorCredentialField {
	t.Helper()
	for _, field := range option.CredentialFields {
		if field.Key == key {
			return field
		}
	}
	t.Fatalf("连接器 %s 凭据字段缺少 %s", option.ConnectorID, key)
	return ConnectorCredentialField{}
}

func rerankIDs(options []ConnectorOption) []string {
	ids := make([]string, 0, len(options))
	for _, option := range options {
		ids = append(ids, option.ConnectorID)
	}
	return ids
}

// TestConnectorDefaultExactModelNames 锁定 P2b2 registry 默认 exact 名访问器
// （自定义模型与模型映射设计 §11.5）：返回矩阵序 exact 具体名；no_default 组
// 合与未知 vendor/domain 返回 (nil, false)，调用方按账户级失败/重派生失败
// 处理，不得回落任何 vendor 级清单或目录兜底。
func TestConnectorDefaultExactModelNames(t *testing.T) {
	names, ok := ConnectorDefaultExactModelNames(VendorGPT, DomainChat)
	if !ok || len(names) != len(vendorSeedDefaultModels[VendorGPT]) {
		t.Fatalf("gpt chat 默认名数量：%v ok=%v", names, ok)
	}
	for index, want := range vendorSeedDefaultModels[VendorGPT] {
		if names[index] != want {
			t.Fatalf("gpt chat 默认名应保持矩阵序 %d：%q != %q", index, names[index], want)
		}
	}

	xai, ok := ConnectorDefaultExactModelNames(VendorXAI, DomainChat)
	if !ok || len(xai) != 3 || xai[0] != "grok-4.7" {
		t.Fatalf("xai chat 默认名：%v ok=%v", xai, ok)
	}
	video, ok := ConnectorDefaultExactModelNames(VendorXAI, DomainVideo)
	if !ok || len(video) != 1 || video[0] != "grok-imagine-video-1.5" {
		t.Fatalf("xai video 默认名应与 chat 域区分：%v ok=%v", video, ok)
	}

	for _, vendor := range []string{VendorVolcengine, VendorQwen} {
		if names, ok := ConnectorDefaultExactModelNames(vendor, DomainChat); ok || names != nil {
			t.Fatalf("%s chat 为 no_default，应返回 (nil, false)：%v ok=%v", vendor, names, ok)
		}
	}
	if names, ok := ConnectorDefaultExactModelNames("no-such-vendor", DomainChat); ok || names != nil {
		t.Fatalf("未知 vendor 应返回 (nil, false)：%v ok=%v", names, ok)
	}
	if names, ok := ConnectorDefaultExactModelNames(VendorGPT, "no-such-domain"); ok || names != nil {
		t.Fatalf("未知 domain 应返回 (nil, false)：%v ok=%v", names, ok)
	}
}

// TestConnectorOptionsDefaultProtocolProfile 钉住新建默认协议档案的投影标记：
// 每个 vendor 恰有一个 preset 的连接器行带 defaultProtocolProfile=true，且
// 该 preset 与 registry 的默认档案表一致。DeepSeek/GLM 必须落在 OpenAI 面
// （字典序会把 Anthropic preset 排在前面，前端不得再按排序猜默认档案）。
func TestConnectorOptionsDefaultProtocolProfile(t *testing.T) {
	byVendor := map[string]map[string]bool{}
	for _, option := range connectorOptions() {
		if !option.DefaultProtocolProfile {
			continue
		}
		presets := byVendor[option.VendorCode]
		if presets == nil {
			presets = map[string]bool{}
			byVendor[option.VendorCode] = presets
		}
		presets[option.ProtocolProfileID] = true
	}
	for _, combo := range AllowedConnectorCombos() {
		if _, ok := byVendor[combo.Vendor]; ok {
			continue
		}
		t.Fatalf("vendor %s 没有任何 defaultProtocolProfile 标记", combo.Vendor)
	}
	for vendor, presets := range byVendor {
		if len(presets) != 1 {
			t.Fatalf("vendor %s 的默认协议档案应恰有一个，实际 %v", vendor, presets)
		}
		want := connectorDefaultPresetByVendor[vendor]
		if !presets[want] {
			t.Fatalf("vendor %s 的默认协议档案标记 %v，want %s", vendor, presets, want)
		}
	}
	if preset := connectorDefaultPresetByVendor[VendorDeepSeek]; preset != PresetDeepSeekOpenAIV1 {
		t.Fatalf("deepseek 默认协议档案 = %s, want %s", preset, PresetDeepSeekOpenAIV1)
	}
	if preset := connectorDefaultPresetByVendor[VendorGLM]; preset != PresetGLMGeneralOpenAIV1 {
		t.Fatalf("glm 默认协议档案 = %s, want %s", preset, PresetGLMGeneralOpenAIV1)
	}
	for _, option := range ConnectorOptionsForDomain(DomainChat) {
		if option.VendorCode == VendorDeepSeek && option.ProtocolProfileID == PresetDeepSeekAnthropicV1 && option.DefaultProtocolProfile {
			t.Fatalf("deepseek anthropic 档不得标记为默认档案：%v", option)
		}
		if option.VendorCode == VendorGLM && option.ProtocolProfileID == PresetGLMCodingAnthropicV1 && option.DefaultProtocolProfile {
			t.Fatalf("glm coding anthropic 档不得标记为默认档案：%v", option)
		}
	}
}

func TestDefaultProtocolProfileForVendorRegistry(t *testing.T) {
	cases := map[string]string{
		VendorGPT:       PresetGPTOpenAIV1,
		VendorXAI:       PresetXAIOpenAIV1,
		VendorDeepSeek:  PresetDeepSeekOpenAIV1,
		VendorAnthropic: PresetAnthropicV1,
		VendorGemini:    PresetGeminiNativeV1Beta,
		VendorGLM:       PresetGLMGeneralOpenAIV1,
		// minimax 默认档 2026-12-01 放宽批改对话 OpenAI 档（chat 创建默认态）。
		VendorMiniMax:    PresetMiniMaxOpenAIV1,
		VendorVolcengine: PresetVolcengineArk,
		VendorQwen:       PresetQwenDashScope,
		VendorMoonshot:   PresetMoonshotOpenAIV1,
		VendorGeneric:    PresetGenericOpenAIV1,
	}
	for vendor, want := range cases {
		if got := DefaultProtocolProfileForVendor(vendor); got != want {
			t.Fatalf("vendor %s 默认 preset = %q, want %q", vendor, got, want)
		}
	}
	if got := DefaultProtocolProfileForVendor("  GLM  "); got != PresetGLMGeneralOpenAIV1 {
		t.Fatalf("默认 preset 查询应归一空白与大小写，got %q", got)
	}
	if got := DefaultProtocolProfileForVendor("unknown"); got != "" {
		t.Fatalf("未知 vendor 默认 preset 应为空，got %q", got)
	}
}

func TestPresetProfileIDRegistry(t *testing.T) {
	cases := map[string]string{
		PresetGPTOpenAIV1:            "profile_gpt_openai_v1",
		PresetXAIOpenAIV1:            "profile_xai_openai_v1",
		PresetDeepSeekOpenAIV1:       "profile_deepseek_openai_v1",
		PresetDeepSeekAnthropicV1:    "profile_deepseek_anthropic_v1",
		PresetAnthropicV1:            "profile_anthropic_anthropic_v1",
		PresetAnthropicOpenAIV1:      "profile_anthropic_openai_v1",
		PresetGeminiOpenAIChatV1Beta: "profile_gemini_openai_chat_v1beta",
		PresetGeminiNativeV1Beta:     "profile_gemini_native_v1beta",
		PresetGLMGeneralOpenAIV1:     "profile_glm_general_openai_v1",
		PresetGLMCodingAnthropicV1:   "profile_glm_coding_anthropic_v1",
		PresetMiniMaxMedia:           "profile_minimax_openai_v1",
		PresetMiniMaxOpenAIV1:        "profile_minimax_chat_openai_v1",
		PresetMiniMaxAnthropicV1:     "profile_minimax_anthropic_v1",
		PresetVolcengineArk:          "profile_volcengine_openai_v1",
		PresetVolcengineOpenSpeech:   "profile_volcengine_openspeech_v1",
		PresetVolcengineAnthropicV1:  "profile_volcengine_anthropic_v1",
		PresetQwenDashScope:          "profile_qwen_openai_v1",
		PresetQwenAnthropicV1:        "profile_qwen_anthropic_v1",
		PresetMoonshotOpenAIV1:       "profile_moonshot_openai_v1",
		PresetMoonshotAnthropicV1:    "profile_moonshot_anthropic_v1",
		PresetGenericOpenAIV1:        "profile_generic_openai_v1",
		PresetGenericAnthropicV1:     "profile_generic_anthropic_v1",
		PresetGenericGeminiV1Beta:    "profile_generic_gemini_v1beta",
	}
	if len(cases) != len(connectorPresetRecords) {
		t.Fatalf("ProfileID 用例数 = %d, registry preset 数 = %d：新增 preset 必须同步 ProfileID", len(cases), len(connectorPresetRecords))
	}
	for preset, want := range cases {
		got, ok := PresetProfileID(preset)
		if !ok || got != want {
			t.Fatalf("preset %q ProfileID = %q/%v, want %q", preset, got, ok, want)
		}
		reverse, ok := PresetForProfileID(want)
		if !ok || reverse != preset {
			t.Fatalf("profile %q 反查 = %q/%v, want %q", want, reverse, ok, preset)
		}
	}
	for _, domain := range []string{DomainChat, DomainVideo, DomainAudio, DomainImage, DomainEmbedding, DomainRerank} {
		for _, option := range ConnectorOptionsForDomain(domain) {
			if option.ProtocolProfileID == "" {
				t.Fatalf("domain %s 连接器 %s 缺少 protocolProfileId 投影", domain, option.ConnectorID)
			}
			if _, ok := PresetProfileID(option.ProtocolProfileID); !ok {
				t.Fatalf("连接器 %s 的 protocolProfileId %q 未注册", option.ConnectorID, option.ProtocolProfileID)
			}
		}
	}
}
