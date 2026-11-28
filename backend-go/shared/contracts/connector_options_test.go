// connector_options_test.go —— 连接器投影数据守护（自定义模型与模型映射
// 设计 §11.1/§304）：
//   - 矩阵覆盖：45 条允许连接组合 × 对应 domain 的默认声明每项「非空或
//     显式 no_default（带依据）」，不允许空数组含糊放行；
//   - 数据来源：矩阵模型名 ⊆ vendor 级 default_supported_models_json
//     （maintenance pgSeedProviders 的原序清单，本文件持有一份引用副本并
//     注明来源；上游「vendor 默认清单 ⊆ 可见内置目录」由 maintenance
//     provider_defaults_catalog_invariant_test.go 锁定，两级合取即
//     「矩阵 ⊆ 可见目录」）；媒体域不得出现 chat 默认名（按 vendor 逐域
//     两两不相交断言）；
//   - 投影形状：字段非空、OAuth 连接器端点非空、chat 域复用
//     AllowedEndpointModeCombos、五域显式空、JSON 键固定。
package contracts

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// vendorSeedDefaultModels 是 maintenance pgSeedProviders 各 vendor
// DefaultSupportedModelsJSON 的引用副本（2026-11-26 核对，原序保留）。
// 上游种子调整时同步本副本；矩阵名超出本副本即破坏「默认清单迁移」来源
// 约束（设计 §11.1：一次性迁入，不新增第二来源）。
var vendorSeedDefaultModels = map[string][]string{
	VendorGPT:        {"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-terra", "gpt-6.1-sol", "gpt-6-sol", "gpt-6-luna", "gpt-6-astra", "gpt-5.6-terra", "gpt-5.6-sol"},
	VendorXAI:        {"grok-4.7", "grok-4.6", "grok-4.5", "grok-imagine-video-1.5"},
	VendorDeepSeek:   {"deepseek-flash", "deepseek-v4.1-flash", "deepseek-v4-pro"},
	VendorAnthropic:  {"claude-opus-5-5", "claude-fable-5-1", "claude-opus-5", "claude-sonnet-5"},
	VendorGemini:     {"gemini-3.8-flash", "gemini-3.7-flash", "gemini-3.6-flash", "gemini-3.5-flash-lite"},
	VendorGLM:        {"glm-5.4", "glm-5.3", "glm-5.2", "glm-5.1", "glm-5", "glm-5-turbo", "glm-4.7-flashx", "glm-4.7-flash"},
	VendorMiniMax:    {"MiniMax-Hailuo-2.3", "speech-2.8-turbo"},
	VendorVolcengine: {"doubao-seedance-2-0-mini-260615", "volc.seedasr.auc"},
	VendorQwen:       {"wan2.2-t2v-plus"},
}

// TestConnectorOptionsMatrixCoverage 断言 45 条允许连接组合按
// (vendor, domain) 的默认声明每项「非空或显式 no_default」，并按 (preset,
// domain) 组合去重统计（同一 (preset, domain) 承载多条账户类型组合，默认
// 声明共享），清单输出供交付报告引用。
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
	// 33 个 (preset, domain) 组合里 16 个有默认、17 个显式 no_default
	//（2026-11-26 归域统计；数据调整时随测试同步修订）。
	if len(withDefaults) != 16 {
		t.Fatalf("有默认的 (preset, domain) 组合 = %d, want 16", len(withDefaults))
	}
	if len(noDefaults) != 17 {
		t.Fatalf("显式 no_default 的 (preset, domain) 组合 = %d, want 17（%v）", len(noDefaults), noDefaults)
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
// 凭据字段、OAuth 端点、默认 Base URL 与域排序。
func TestConnectorOptionsRecordShape(t *testing.T) {
	options := connectorOptions()
	if len(options) != 20 {
		t.Fatalf("连接器数 = %d, want 20（45 组合按 driver×账户类型×oauthType×preset 分组）", len(options))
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
		if option.VendorCode == "" || option.DriverCode == "" || option.AccountType == "" {
			t.Fatalf("connectorId=%s: 身份一等字段缺失（vendor=%q driver=%q accountType=%q）",
				option.ConnectorID, option.VendorCode, option.DriverCode, option.AccountType)
		}
		if option.ProtocolProfileID == "" || !HasConnectionPreset(option.ProtocolProfileID) {
			t.Fatalf("connectorId=%s: protocolProfileId %q 未注册", option.ConnectorID, option.ProtocolProfileID)
		}
		if option.ProtocolSurfaceCode != nil && *option.ProtocolSurfaceCode == "" {
			t.Fatalf("connectorId=%s: protocolSurfaceCode 不得为空串（纯媒体必须为 null）", option.ConnectorID)
		}
		if strings.TrimSpace(option.DefaultBaseURL) == "" {
			t.Fatalf("connectorId=%s: defaultBaseUrl 为空（14 preset 均有注册值）", option.ConnectorID)
		}
		if len(option.CredentialFields) == 0 {
			t.Fatalf("connectorId=%s: credentialFields 为空", option.ConnectorID)
		}
		for _, field := range option.CredentialFields {
			if field.Key == "" || field.Label == "" {
				t.Fatalf("connectorId=%s: 凭据字段键/标签为空（%+v）", option.ConnectorID, field)
			}
			if field.InputType != ConnectorCredentialInputText &&
				field.InputType != ConnectorCredentialInputPassword &&
				field.InputType != ConnectorCredentialInputSelect {
				t.Fatalf("connectorId=%s: 凭据字段 %q inputType 非法（%q）", option.ConnectorID, field.Key, field.InputType)
			}
			if field.InputType == ConnectorCredentialInputSelect && len(field.Options) == 0 {
				t.Fatalf("connectorId=%s: 枚举字段 %q 缺少 options", option.ConnectorID, field.Key)
			}
			if len(field.Options) > 0 {
				seen := map[string]bool{}
				for _, item := range field.Options {
					if strings.TrimSpace(item.Value) == "" || strings.TrimSpace(item.Label) == "" || seen[item.Value] {
						t.Fatalf("connectorId=%s: 字段 %q options 非法（%+v）", option.ConnectorID, field.Key, field.Options)
					}
					seen[item.Value] = true
				}
				if field.DefaultValue != "" && !seen[field.DefaultValue] {
					t.Fatalf("connectorId=%s: 字段 %q defaultValue %q 不在 options 中", option.ConnectorID, field.Key, field.DefaultValue)
				}
			}
			for _, condition := range field.RequiredWhen {
				if strings.TrimSpace(condition.Field) == "" || len(condition.Values) == 0 {
					t.Fatalf("connectorId=%s: 字段 %q requiredWhen 条件为空", option.ConnectorID, field.Key)
				}
			}
		}
		isOAuth := option.OAuth != nil
		shouldBeOAuth := record.AccountType == AccountTypeOAuth || record.AccountType == AccountTypeGoogleOAuth
		if isOAuth != shouldBeOAuth {
			t.Fatalf("connectorId=%s: oauth 投影与账户类型不一致（oauth=%v）", option.ConnectorID, isOAuth)
		}
		if !isOAuth {
			continue
		}
		if !strings.HasPrefix(option.OAuth.AuthorizationURL, "https://") {
			t.Fatalf("connectorId=%s: authorizationUrl 非法（%q）", option.ConnectorID, option.OAuth.AuthorizationURL)
		}
		if _, err := url.Parse(option.OAuth.AuthorizationURL); err != nil {
			t.Fatalf("connectorId=%s: authorizationUrl 解析失败（%q）", option.ConnectorID, option.OAuth.AuthorizationURL)
		}
		if _, err := url.Parse(option.OAuth.RefreshURL); err != nil || !strings.HasPrefix(option.OAuth.RefreshURL, "https://") {
			t.Fatalf("connectorId=%s: refreshUrl 非法（%q）", option.ConnectorID, option.OAuth.RefreshURL)
		}
		// google_oauth 行必须携带 oauth type 三值之一；oauth 行的注册表
		// oauth_type 为 SQL NULL，投影为空串（registry 忠实语义）。
		if record.AccountType == AccountTypeGoogleOAuth && option.OAuth.OAuthType == "" {
			t.Fatalf("connectorId=%s: google_oauth 连接器 oauthType 为空", option.ConnectorID)
		}
		if record.AccountType == AccountTypeOAuth && option.OAuth.OAuthType != "" {
			t.Fatalf("connectorId=%s: oauth 行 oauthType 应为空串（SQL NULL）：%q", option.ConnectorID, option.OAuth.OAuthType)
		}
	}

	// 凭据字段按连接器区分：volcengine_ark 只有 api_key；openspeech 额外要求
	// 单值 speech_token（新版语音控制台 API Key）；退役的 speech_appid 不得
	// 再出现在任何连接器投影中。
	ark := connectorOptionByID(t, options, "volcengine.api_key.volcengine_ark")
	if keys := credentialFieldKeys(ark); !slices.Equal(keys, []string{"api_key"}) {
		t.Fatalf("volcengine_ark 凭据字段 = %v, want [api_key]", keys)
	}
	openSpeech := connectorOptionByID(t, options, "volcengine.api_key.volcengine_openspeech")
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
	// gpt OAuth 带可选自定义 Client ID；anthropic 的 access_token 必填。
	gptOAuthFull := connectorOptionByID(t, options, "gpt.oauth.gpt_openai_v1")
	if !slices.Contains(credentialFieldKeys(gptOAuthFull), "client_id") {
		t.Fatalf("gpt oauth 凭据字段缺少 client_id：%v", credentialFieldKeys(gptOAuthFull))
	}
	anthropicOAuth := connectorOptionByID(t, options, "anthropic.oauth.anthropic_v1")
	if access := credentialFieldByKey(t, anthropicOAuth, "access_token"); !access.Required {
		t.Fatalf("anthropic oauth access_token 必须必填：%+v", access)
	}
	// google_oauth 按 oauthType 投影不同凭据形态：内置 client 的 code_assist/
	// google_one 不投影 Client ID/Secret，project_id 条件必填；ai_studio 自带
	// client，manual/refresh_token 形态必填 Client ID/Secret；tier_id 是封闭
	// 枚举（select + options + defaultValue）。
	googleOAuth := connectorOptionByID(t, options, "gemini.google_oauth.code_assist.gemini_native_v1beta")
	googleKeys := credentialFieldKeys(googleOAuth)
	for _, want := range []string{"access_token", "refresh_token", "project_id", "quota_project_id", "tier_id"} {
		if !slices.Contains(googleKeys, want) {
			t.Fatalf("gemini google_oauth 凭据字段缺少 %s（%v）", want, googleKeys)
		}
	}
	for _, forbidden := range []string{"client_id", "client_secret"} {
		if slices.Contains(googleKeys, forbidden) {
			t.Fatalf("code_assist 使用内置 client，不得投影 %s（%v）", forbidden, googleKeys)
		}
	}
	if access := credentialFieldByKey(t, googleOAuth, "access_token"); len(access.RequiredWhen) != 1 ||
		access.RequiredWhen[0].Field != "oauthMode" || !slices.Equal(access.RequiredWhen[0].Values, []string{"access_token"}) {
		t.Fatalf("code_assist access_token 条件必填规则不符：%+v", access.RequiredWhen)
	}
	if project := credentialFieldByKey(t, googleOAuth, "project_id"); len(project.RequiredWhen) != 1 ||
		project.RequiredWhen[0].Field != "oauthMode" || !slices.Equal(project.RequiredWhen[0].Values, []string{"access_token"}) {
		t.Fatalf("code_assist project_id 条件必填规则不符：%+v", project.RequiredWhen)
	}
	codeAssistTier := credentialFieldByKey(t, googleOAuth, "tier_id")
	if codeAssistTier.InputType != ConnectorCredentialInputSelect || codeAssistTier.DefaultValue != "gcp_standard" ||
		!slices.Equal(connectorOptionValues(codeAssistTier.Options), []string{"gcp_standard", "gcp_enterprise"}) {
		t.Fatalf("code_assist tier_id 枚举投影不符：%+v", codeAssistTier)
	}

	googleOne := connectorOptionByID(t, options, "gemini.google_oauth.google_one.gemini_native_v1beta")
	googleOneTier := credentialFieldByKey(t, googleOne, "tier_id")
	if googleOneTier.DefaultValue != "google_one_free" ||
		!slices.Equal(connectorOptionValues(googleOneTier.Options), []string{"google_one_free", "google_ai_pro", "google_ai_ultra"}) {
		t.Fatalf("google_one tier_id 枚举投影不符：%+v", googleOneTier)
	}

	aiStudio := connectorOptionByID(t, options, "gemini.google_oauth.ai_studio.gemini_native_v1beta")
	aiStudioKeys := credentialFieldKeys(aiStudio)
	for _, want := range []string{"access_token", "refresh_token", "client_id", "client_secret", "project_id", "quota_project_id", "tier_id"} {
		if !slices.Contains(aiStudioKeys, want) {
			t.Fatalf("ai_studio google_oauth 凭据字段缺少 %s（%v）", want, aiStudioKeys)
		}
	}
	clientID := credentialFieldByKey(t, aiStudio, "client_id")
	if len(clientID.RequiredWhen) != 1 || clientID.RequiredWhen[0].Field != "oauthMode" ||
		!slices.Equal(clientID.RequiredWhen[0].Values, []string{"manual", "refresh_token"}) {
		t.Fatalf("ai_studio client_id 条件必填规则不符：%+v", clientID.RequiredWhen)
	}
	if project := credentialFieldByKey(t, aiStudio, "project_id"); len(project.RequiredWhen) != 0 {
		t.Fatalf("ai_studio project_id 不得条件必填：%+v", project.RequiredWhen)
	}
	aiStudioTier := credentialFieldByKey(t, aiStudio, "tier_id")
	if aiStudioTier.DefaultValue != "aistudio_free" ||
		!slices.Equal(connectorOptionValues(aiStudioTier.Options), []string{"aistudio_free", "aistudio_paid"}) {
		t.Fatalf("ai_studio tier_id 枚举投影不符：%+v", aiStudioTier)
	}
}

// TestConnectorOptionsDomainFilterAndModes 断言域过滤、chat 域 mode 复用
// AllowedEndpointModeCombos 与五域显式空数组。
func TestConnectorOptionsDomainFilterAndModes(t *testing.T) {
	chat := ConnectorOptionsForDomain(DomainChat)
	// chat 连接器：20 个连接器中除 minimax_media 与 volcengine_openspeech
	//（纯媒体）外全部支持 chat。
	if len(chat) != 18 {
		t.Fatalf("chat 域连接器数 = %d, want 18", len(chat))
	}
	for _, option := range chat {
		if len(option.EndpointModeCombos) == 0 {
			t.Fatalf("connectorId=%s: chat 域 endpointModeCombos 为空", option.ConnectorID)
		}
		want := AllowedModes(DomainChat, option.ProtocolProfileID, optionCredentialAccountTypeForTest(option), optionOAuthTypeForTest(option))
		if !slices.Equal(option.EndpointModeCombos, want) {
			t.Fatalf("connectorId=%s: chat modes = %v, want AllowedModes %v", option.ConnectorID, option.EndpointModeCombos, want)
		}
		if slices.Contains(option.EndpointModeCombos, ModeEmbeddingsJSON) || slices.Contains(option.EndpointModeCombos, ModeRerankJSON) {
			t.Fatalf("connectorId=%s: chat 域出现 embedding/rerank mode", option.ConnectorID)
		}
	}

	// 五域显式空数组（不展开 mode）。
	for _, domain := range []string{DomainVideo, DomainAudio, DomainImage, DomainEmbedding, DomainRerank} {
		for _, option := range ConnectorOptionsForDomain(domain) {
			if len(option.EndpointModeCombos) != 0 {
				t.Fatalf("domain=%s connectorId=%s: 五域必须显式空 modes（%v）", domain, option.ConnectorID, option.EndpointModeCombos)
			}
			if option.EndpointModeCombos == nil {
				t.Fatalf("domain=%s connectorId=%s: endpointModeCombos 必须是空数组而非 null", domain, option.ConnectorID)
			}
		}
	}

	// 域成员抽查：embedding 只有 gpt api_key 与 qwen；rerank 只有 qwen。
	embedding := ConnectorOptionsForDomain(DomainEmbedding)
	if len(embedding) != 2 {
		t.Fatalf("embedding 域连接器数 = %d, want 2", len(embedding))
	}
	for _, option := range embedding {
		if option.ConnectorID != "gpt.api_key.gpt_openai_v1" && option.ConnectorID != "qwen.api_key.qwen_dashscope" {
			t.Fatalf("embedding 域出现意外连接器：%s", option.ConnectorID)
		}
	}
	rerank := ConnectorOptionsForDomain(DomainRerank)
	if len(rerank) != 1 || rerank[0].ConnectorID != "qwen.api_key.qwen_dashscope" {
		t.Fatalf("rerank 域连接器 = %v, want [qwen.api_key.qwen_dashscope]", rerankIDs(rerank))
	}

	// 默认矩阵抽查：gpt chat 9 条（原序）、xai video 单条、minimax video、
	// volcengine audio、qwen chat 显式无默认。
	gptChat := connectorOptionByID(t, chat, "gpt.api_key.gpt_openai_v1")
	if len(gptChat.DefaultSupportedModels) != 9 || gptChat.DefaultSupportedModels[0].Model != "gpt-6.2-sol" {
		t.Fatalf("gpt api_key chat 默认 = %v", gptChat.DefaultSupportedModels)
	}
	// gpt OAuth 行与 API Key 行是两个连接器，共享同一 vendor × domain 默认。
	gptOAuth := connectorOptionByID(t, chat, "gpt.oauth.gpt_openai_v1")
	if len(gptOAuth.DefaultSupportedModels) != 9 {
		t.Fatalf("gpt oauth chat 默认 = %v", gptOAuth.DefaultSupportedModels)
	}
	video := ConnectorOptionsForDomain(DomainVideo)
	xaiVideo := connectorOptionByID(t, video, "xai.api_key.xai_openai_v1")
	if len(xaiVideo.DefaultSupportedModels) != 1 || xaiVideo.DefaultSupportedModels[0].Model != "grok-imagine-video-1.5" {
		t.Fatalf("xai video 默认 = %v", xaiVideo.DefaultSupportedModels)
	}
	minimaxVideo := connectorOptionByID(t, video, "minimax.api_key.minimax_media")
	if len(minimaxVideo.DefaultSupportedModels) != 1 || minimaxVideo.DefaultSupportedModels[0].Model != "MiniMax-Hailuo-2.3" {
		t.Fatalf("minimax video 默认 = %v（保留原始大小写）", minimaxVideo.DefaultSupportedModels)
	}
	audio := ConnectorOptionsForDomain(DomainAudio)
	volcAudio := connectorOptionByID(t, audio, "volcengine.api_key.volcengine_openspeech")
	if len(volcAudio.DefaultSupportedModels) != 1 || volcAudio.DefaultSupportedModels[0].Model != "volc.seedasr.auc" {
		t.Fatalf("volcengine openspeech audio 默认 = %v", volcAudio.DefaultSupportedModels)
	}
	qwenChat := connectorOptionByID(t, chat, "qwen.api_key.qwen_dashscope")
	if len(qwenChat.DefaultSupportedModels) != 0 {
		t.Fatalf("qwen chat 默认应为显式 no_default（空数组）：%v", qwenChat.DefaultSupportedModels)
	}
	if qwenChat.DefaultSupportedModels == nil {
		t.Fatal("qwen chat no_default 的 defaultSupportedModels 必须是空数组而非 null")
	}

	// gemini google_oauth 三种 oauth type 各成一个连接器，OAuth 端点一致而
	// oauthType 随行区分。
	byID := map[string]ConnectorOption{}
	for _, option := range chat {
		byID[option.ConnectorID] = option
	}
	seenTypes := map[string]bool{}
	for _, oauthType := range []string{OAuthTypeCodeAssist, OAuthTypeGoogleOne, OAuthTypeAIStudio} {
		id := "gemini.google_oauth." + oauthType + ".gemini_native_v1beta"
		option, ok := byID[id]
		if !ok {
			t.Fatalf("chat 域缺少连接器 %s", id)
		}
		if option.OAuth == nil || option.OAuth.OAuthType != oauthType {
			t.Fatalf("连接器 %s oauth 投影不符：%+v", id, option.OAuth)
		}
		if option.OAuth.AuthorizationURL != "https://accounts.google.com/o/oauth2/v2/auth" ||
			option.OAuth.RefreshURL != "https://oauth2.googleapis.com/token" {
			t.Fatalf("连接器 %s 端点不符：%+v", id, option.OAuth)
		}
		seenTypes[oauthType] = true
	}
	if len(seenTypes) != 3 {
		t.Fatalf("gemini google_oauth 连接器类型数 = %d, want 3", len(seenTypes))
	}

	// 未知域返回空切片（HTTP 层 400 的契约前置）。
	if unknown := ConnectorOptionsForDomain("agent"); len(unknown) != 0 {
		t.Fatalf("未知域应返回空切片：%v", unknown)
	}
	if !IsValidConnectorDomain(DomainChat) || IsValidConnectorDomain("") || IsValidConnectorDomain("agents") {
		t.Fatalf("IsValidConnectorDomain 域判定不符")
	}
}

// TestConnectorOptionsJSONFixedFields 断言投影载荷键集固定（§304 十字段）
// 且 API Key 连接器 oauth 为 null，不出现内部注册表对象字段。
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
		"accountType", "oauthType", "protocolProfileId", "providerProtocolProfileId",
		"defaultProtocolProfile", "protocolSurfaceCode", "credentialFields",
		"defaultBaseUrl", "oauth", "defaultSupportedModels", "endpointModeCombos",
	}
	internalLeak := []string{"vocabulary", "operationTemplates", "allowedBasePathSuffixes", "credentialSchema", "urlBuilderKey", "surface", "authStrategyKey"}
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
			t.Fatalf("投影载荷泄漏内部字段 %q", key)
		}
	}
	// API Key 连接器 oauth 必须是 JSON null。
	apiKey := connectorOptionByID(t, options, "deepseek.api_key.deepseek_openai_v1")
	rawOne, err := json.Marshal(apiKey)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawOne, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if value, present := decoded["oauth"]; !present || value != nil {
		t.Fatalf("api_key 连接器 oauth 必须为 JSON null：%v", decoded["oauth"])
	}
	// 纯媒体 preset 的 protocolSurfaceCode 必须是 JSON null，不是空串。
	media := connectorOptionByID(t, ConnectorOptionsForDomain(DomainAudio), "volcengine.api_key.volcengine_openspeech")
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
	if decodedMedia["accountType"] != AccountTypeAPIKey || decodedMedia["oauthType"] != "" ||
		decodedMedia["protocolProfileId"] != PresetVolcengineOpenSpeech ||
		decodedMedia["vendorCode"] != VendorVolcengine {
		t.Fatalf("媒体连接器身份字段投影不符：%v", decodedMedia)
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

// optionCredentialAccountTypeForTest / optionOAuthTypeForTest 从连接器清单
// 内部记录取账户类型与 oauth type（测试用映射副本）。
func optionCredentialAccountTypeForTest(option ConnectorOption) string {
	parts := strings.Split(option.ConnectorID, ".")
	if len(parts) < 2 {
		return ""
	}
	return parts[1]
}

func optionOAuthTypeForTest(option ConnectorOption) string {
	if option.OAuth == nil {
		return ""
	}
	return option.OAuth.OAuthType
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

func connectorOptionValues(options []ConnectorCredentialOption) []string {
	values := make([]string, 0, len(options))
	for _, option := range options {
		values = append(values, option.Value)
	}
	return values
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
	if preset := connectorDefaultPresetByVendor[VendorGLM]; preset != PresetGLMCodingOpenAIV1 {
		t.Fatalf("glm 默认协议档案 = %s, want %s", preset, PresetGLMCodingOpenAIV1)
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

func TestConnectorOAuthEndpointsRegistry(t *testing.T) {
	cases := []struct {
		driver string
		auth   string
		token  string
	}{
		{DriverGPT, "https://auth.openai.com/oauth/authorize", "https://auth.openai.com/oauth/token"},
		{DriverXAI, "https://auth.x.ai/oauth2/authorize", "https://auth.x.ai/oauth2/token"},
		{DriverAnthropic, "https://claude.ai/oauth/authorize", "https://platform.claude.com/v1/oauth/token"},
		{DriverGemini, "https://accounts.google.com/o/oauth2/v2/auth", "https://oauth2.googleapis.com/token"},
	}
	for _, testCase := range cases {
		info, ok := ConnectorOAuthEndpoints(testCase.driver)
		if !ok {
			t.Fatalf("driver %s 缺少 registry OAuth 端点", testCase.driver)
		}
		if info.AuthorizationURL != testCase.auth || info.RefreshURL != testCase.token {
			t.Fatalf("driver %s 端点 = %+v, want auth=%s token=%s", testCase.driver, info, testCase.auth, testCase.token)
		}
	}
	if _, ok := ConnectorOAuthEndpoints("unknown-driver"); ok {
		t.Fatal("未知 driver 必须返回 false")
	}
}

func TestDefaultProtocolProfileForVendorRegistry(t *testing.T) {
	cases := map[string]string{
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
	for vendor, want := range cases {
		if got := DefaultProtocolProfileForVendor(vendor); got != want {
			t.Fatalf("vendor %s 默认 preset = %q, want %q", vendor, got, want)
		}
	}
	if got := DefaultProtocolProfileForVendor("  GLM  "); got != PresetGLMCodingOpenAIV1 {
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
		PresetGeminiOpenAIChatV1Beta: "profile_gemini_openai_chat_v1beta",
		PresetGeminiNativeV1Beta:     "profile_gemini_native_v1beta",
		PresetGLMGeneralOpenAIV1:     "profile_glm_general_openai_v1",
		PresetGLMCodingOpenAIV1:      "profile_glm_coding_openai_v1",
		PresetGLMCodingAnthropicV1:   "profile_glm_coding_anthropic_v1",
		PresetMiniMaxMedia:           "profile_minimax_openai_v1",
		PresetVolcengineArk:          "profile_volcengine_openai_v1",
		PresetVolcengineOpenSpeech:   "profile_volcengine_openspeech_v1",
		PresetQwenDashScope:          "profile_qwen_openai_v1",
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
			if option.ProviderProtocolProfileID == "" {
				t.Fatalf("domain %s 连接器 %s 缺少 providerProtocolProfileId 投影", domain, option.ConnectorID)
			}
			if reverse, ok := PresetForProfileID(option.ProviderProtocolProfileID); !ok || reverse != option.ProtocolProfileID {
				t.Fatalf("连接器 %s 的 profile/preset 投影不一致：%q/%q", option.ConnectorID, option.ProviderProtocolProfileID, option.ProtocolProfileID)
			}
		}
	}
}
