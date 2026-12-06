package contracts

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// testDriverCodes 是全部 11 个 connection driver（2026-11-30 增 moonshot/Kimi；
// 2026-12-02 增 generic 通用中转）。
var testDriverCodes = []string{
	DriverGPT, DriverXAI, DriverDeepSeek, DriverAnthropic,
	DriverGemini, DriverGLM, DriverMiniMax, DriverVolcengine, DriverQwen,
	DriverMoonshot, DriverGeneric,
}

// testPresets 是全部 23 个 connection preset（2026-11-30 moonshot 接入后为 15：
// GLM Coding OpenAI 档案已随 OAuth/账户类型退场删除；2026-12-01 官方文档放宽
// 批增 5 个对话档为 20；2026-12-02 通用中转批增 3 个 generic 档为 23）。
var testPresets = []string{
	PresetGPTOpenAIV1, PresetXAIOpenAIV1, PresetDeepSeekOpenAIV1, PresetDeepSeekAnthropicV1,
	PresetAnthropicV1, PresetAnthropicOpenAIV1, PresetGeminiOpenAIChatV1Beta, PresetGeminiNativeV1Beta,
	PresetGLMGeneralOpenAIV1, PresetGLMCodingAnthropicV1,
	PresetMiniMaxMedia, PresetMiniMaxOpenAIV1, PresetMiniMaxAnthropicV1,
	PresetVolcengineArk, PresetVolcengineOpenSpeech, PresetVolcengineAnthropicV1, PresetQwenDashScope,
	PresetQwenAnthropicV1, PresetMoonshotOpenAIV1, PresetMoonshotAnthropicV1,
	PresetGenericOpenAIV1, PresetGenericAnthropicV1, PresetGenericGeminiV1Beta,
}

// testDomains 是 6 个 capability domain（2026-11-21 向量/重排拆分批四值→六值）。
var testDomains = []string{DomainChat, DomainVideo, DomainAudio, DomainImage, DomainEmbedding, DomainRerank}

// trailingFieldPattern 匹配 canonical JSON 中 defaultBaseUrl 之后仍有后续字段的
// 反例（defaultBaseUrl 必须是每元素的末位字段，其后只允许元素收尾 `}`）。
var trailingFieldPattern = regexp.MustCompile(`"defaultBaseUrl":(null|"[^"]*"),`)

func toSet(values []string) map[string]struct{} {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		set[value] = struct{}{}
	}
	return set
}

func setsEqual(a, b map[string]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for value := range a {
		if _, ok := b[value]; !ok {
			return false
		}
	}
	return true
}

func stringSliceContains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// TestConnectorRegistryComboCounts 断言 2026-12-02 通用中转批后的 45 条
// （driver × preset × domain）连接组合与按 driver 计数（通用批新增 8 条：
// generic_openai 六域 + generic_anthropic chat + generic_gemini chat）。
func TestConnectorRegistryComboCounts(t *testing.T) {
	combos := AllowedConnectorCombos()
	if len(combos) != 45 {
		t.Fatalf("AllowedConnectorCombos() = %d 条, want 45", len(combos))
	}
	counts := ComboDriverCounts()
	expected := map[string]int{
		DriverGPT:        5,
		DriverXAI:        3,
		DriverDeepSeek:   2,
		DriverAnthropic:  2,
		DriverGemini:     4,
		DriverGLM:        4,
		DriverMiniMax:    4,
		DriverVolcengine: 5,
		DriverQwen:       6,
		DriverMoonshot:   2,
		DriverGeneric:    8,
	}
	if len(counts) != len(expected) {
		t.Fatalf("ComboDriverCounts() 覆盖 %d 个 driver, want %d", len(counts), len(expected))
	}
	for driver, want := range expected {
		if counts[driver] != want {
			t.Errorf("driver %q 组合数 = %d, want %d", driver, counts[driver], want)
		}
	}
}

// TestConnectorRegistryModeComboCounts 断言 chat 域单 mode 组合在 2026-12-02
// 通用中转批后的 72 条与按 driver 计数：generic 三档 4+3+6=13（openai
// chat+responses 四值、anthropic messages 三值、gemini generateContent 六值）。
// 并复核每条 chat mode combo 都来自同一份 AllowedModes 推导。
func TestConnectorRegistryModeComboCounts(t *testing.T) {
	modeCombos := AllowedEndpointModeCombos()
	if len(modeCombos) != 72 {
		t.Fatalf("AllowedEndpointModeCombos() = %d 条, want 72", len(modeCombos))
	}
	for _, modeCombo := range modeCombos {
		if modeCombo.Domain != DomainChat {
			t.Fatalf("单 mode 组合清单出现非 chat 域条目: %+v（五域退役后声明面仅 chat 域）", modeCombo)
		}
	}
	counts := ModeComboDriverCounts()
	expected := map[string]int{
		DriverGPT:        4,
		DriverXAI:        4,
		DriverDeepSeek:   6,
		DriverAnthropic:  5,
		DriverGemini:     8,
		DriverGLM:        6,
		DriverMiniMax:    7,
		DriverVolcengine: 7,
		DriverQwen:       6,
		DriverMoonshot:   6,
		DriverGeneric:    13,
	}
	if len(counts) != len(expected) {
		t.Fatalf("ModeComboDriverCounts() 覆盖 %d 个 driver, want %d", len(counts), len(expected))
	}
	for driver, want := range expected {
		if counts[driver] != want {
			t.Errorf("driver %q 单 mode 组合数 = %d, want %d", driver, counts[driver], want)
		}
	}
	// 单 mode 展开与 AllowedModes 同源：chat 组合逐条求和必须等于 72；
	// 五域组合不展开（连接组合清单 45 条，五域 lane 只作域探测形态集）。
	chatModeKeys := make(map[string]struct{}, len(modeCombos))
	for _, modeCombo := range modeCombos {
		chatModeKeys[connectorComboKey(modeCombo.Driver, modeCombo.Preset, modeCombo.Domain)+"\x00"+modeCombo.Mode] = struct{}{}
	}
	sum := 0
	for _, combo := range AllowedConnectorCombos() {
		modes := AllowedModes(combo.Domain, combo.Preset)
		if combo.Domain != DomainChat {
			for _, mode := range modes {
				key := connectorComboKey(combo.Driver, combo.Preset, combo.Domain) + "\x00" + mode
				if _, ok := chatModeKeys[key]; ok {
					t.Fatalf("五域组合 %s 的 mode %q 不应出现在单 mode 清单（五域退役后声明面仅 chat 域）", key, mode)
				}
			}
			continue
		}
		sum += len(modes)
	}
	if sum != 72 {
		t.Fatalf("chat 组合的 AllowedModes 求和 = %d, want 72", sum)
	}
}

// TestConnectorRegistrySortedStable 断言两条清单的排序稳定性契约。
func TestConnectorRegistrySortedStable(t *testing.T) {
	combos := AllowedConnectorCombos()
	for i := 1; i < len(combos); i++ {
		if connectorComboLess(combos[i-1], combos[i]) == connectorComboLess(combos[i], combos[i-1]) && combos[i-1] != combos[i] {
			t.Fatalf("连接组合清单在位置 %d 违反排序: %+v vs %+v", i, combos[i-1], combos[i])
		}
	}
	modeCombos := AllowedEndpointModeCombos()
	for i := 1; i < len(modeCombos); i++ {
		if endpointModeComboLess(modeCombos[i-1], modeCombos[i]) == endpointModeComboLess(modeCombos[i], modeCombos[i-1]) {
			t.Fatalf("单 mode 组合清单在位置 %d 违反排序", i)
		}
	}
}

// TestConnectorRegistryCartesianProduct 遍历 11 driver × 23 preset × 6 domain =
// 1518 组合，断言恰 45 允许、1473 拒绝，且允许集合与 AllowedConnectorCombos()
// 精确一致。
func TestConnectorRegistryCartesianProduct(t *testing.T) {
	total := len(testDriverCodes) * len(testPresets) * len(testDomains)
	if total != 1518 {
		t.Fatalf("笛卡尔积空间 = %d, want 1518", total)
	}
	allowedKeys := make(map[string]struct{}, 45)
	for _, combo := range AllowedConnectorCombos() {
		allowedKeys[connectorComboKey(combo.Driver, combo.Preset, combo.Domain)] = struct{}{}
	}
	allowed, rejected := 0, 0
	for _, driver := range testDriverCodes {
		for _, preset := range testPresets {
			for _, domain := range testDomains {
				verdict := ConnectorComboVerdict(driver, preset, domain)
				if verdict != IsAllowedConnectorCombo(driver, preset, domain) {
					t.Fatalf("ConnectorComboVerdict 与 IsAllowedConnectorCombo 不一致: %s/%s/%s",
						driver, preset, domain)
				}
				key := connectorComboKey(driver, preset, domain)
				_, registered := allowedKeys[key]
				if verdict != registered {
					t.Fatalf("判定结果与注册表清单不一致: %s/%s/%s",
						driver, preset, domain)
				}
				if verdict {
					allowed++
				} else {
					rejected++
				}
			}
		}
	}
	if allowed != 45 {
		t.Fatalf("允许组合数 = %d, want 45", allowed)
	}
	if rejected != 1473 {
		t.Fatalf("拒绝组合数 = %d, want 1473", rejected)
	}
}

// TestDomainLanes 断言向量/重排拆分设计 §3 域 lane 的 13/1/1/4/7/1 与 27 个
// 唯一 mode（2026-11-21 五域退役批：chat lane 仍是声明校验锚集；五域 lane
// 降格为域探测形态集，词表值不变）。
func TestDomainLanes(t *testing.T) {
	if len(capabilityDomainLanes) != 6 {
		t.Fatalf("域 lane 数 = %d, want 6", len(capabilityDomainLanes))
	}
	expected := map[string][]string{
		DomainChat: {
			ModeChatJSON, ModeChatSSE, ModeResponsesJSON, ModeResponsesSSE,
			ModeMessagesJSON, ModeMessagesSSE, ModeMessageTokenCounting,
			ModeGenerateContentJSON, ModeGenerateContentSSE,
			ModeInteractionsJSON, ModeInteractionsSSE, ModeCountTokens, ModeEmbedContent,
		},
		DomainEmbedding: {ModeEmbeddingsJSON},
		DomainRerank:    {ModeRerankJSON},
		DomainVideo:     {ModeVideoCreate, ModeVideoGet, ModeVideoContent, ModeVideoCancel},
		DomainAudio: {
			ModeAudioSpeech, ModeAudioTranscriptionJSON, ModeAudioJobCreate,
			ModeAudioJobGet, ModeAudioJobContent, ModeAudioJobCancel, ModeRealtimeSession,
		},
		DomainImage: {ModeImagesJSON},
	}
	expectedSizes := map[string]int{
		DomainChat:      13,
		DomainEmbedding: 1,
		DomainRerank:    1,
		DomainVideo:     4,
		DomainAudio:     7,
		DomainImage:     1,
	}
	seen := make(map[string]int)
	for domain, want := range expected {
		got, ok := capabilityDomainLanes[domain]
		if !ok {
			t.Fatalf("缺少域 lane %q", domain)
		}
		if len(got) != expectedSizes[domain] {
			t.Errorf("域 %q lane 大小 = %d, want %d", domain, len(got), expectedSizes[domain])
		}
		if !setsEqual(toSet(got), toSet(want)) {
			t.Errorf("域 %q lane 集合不相等: got %v, want %v", domain, got, want)
		}
		for _, mode := range got {
			seen[mode]++
		}
	}
	if len(seen) != 27 {
		t.Fatalf("域 lane 并集 = %d 个唯一 mode, want 27", len(seen))
	}
	for mode, count := range seen {
		if count != 1 {
			t.Errorf("mode %q 出现在 %d 个 lane, want 1", mode, count)
		}
	}
}

// TestPresetVocabularies 按设计 §2.2 词表与 Kimi 接入设计逐 preset 断言集合相等。
func TestPresetVocabularies(t *testing.T) {
	expectedByPreset := map[string]map[string]struct{}{
		// 行 1：*_openai_v1。
		PresetGPTOpenAIV1:        toSet(openAIVocabulary),
		PresetXAIOpenAIV1:        toSet(openAIVocabulary),
		PresetDeepSeekOpenAIV1:   toSet(openAIVocabulary),
		PresetGLMGeneralOpenAIV1: toSet(openAIVocabulary),
		// 行 2：gemini_openai_chat_v1beta。
		PresetGeminiOpenAIChatV1Beta: toSet(geminiOpenAIChatVocabulary),
		// 行 3：*_anthropic_v1。
		PresetDeepSeekAnthropicV1:  toSet(anthropicVocabulary),
		PresetAnthropicV1:          toSet(anthropicVocabulary),
		PresetAnthropicOpenAIV1:    toSet(anthropicOpenAICompatVocabulary),
		PresetGLMCodingAnthropicV1: toSet(anthropicVocabulary),
		// 行 4：gemini_native_v1beta。
		PresetGeminiNativeV1Beta: toSet(geminiNativeVocabulary),
		// 行 5-8：厂商媒体 preset。
		PresetMiniMaxMedia:         toSet(miniMaxMediaVocabulary),
		PresetMiniMaxOpenAIV1:      toSet(minimaxOpenAIChatVocabulary),
		PresetMiniMaxAnthropicV1:   toSet(anthropicVocabulary),
		PresetVolcengineArk:        toSet(volcengineArkVocabulary),
		PresetVolcengineOpenSpeech: toSet(volcengineOpenSpeechVocabulary),
		PresetVolcengineAnthropicV1: toSet(anthropicVocabulary),
		PresetQwenDashScope:        toSet(qwenDashScopeVocabulary),
		PresetQwenAnthropicV1:      toSet(messagesOnlyVocabulary),
		// 2026-11-30 Kimi/moonshot：两条窄词表，不复用宽词表。
		PresetMoonshotOpenAIV1:    toSet(moonshotOpenAIVocabulary),
		PresetMoonshotAnthropicV1: toSet(moonshotAnthropicVocabulary),
		// 2026-12-02 通用中转批：三档分别复用 OpenAI / Anthropic / Gemini 词表，
		// generic_openai 另含 rerank_json。
		PresetGenericOpenAIV1:     toSet(genericOpenAIVocabulary),
		PresetGenericAnthropicV1:  toSet(anthropicVocabulary),
		PresetGenericGeminiV1Beta: toSet(geminiNativeVocabulary),
	}
	if len(expectedByPreset) != 23 {
		t.Fatalf("词表断言覆盖 %d 个 preset, want 23", len(expectedByPreset))
	}
	if len(connectorPresetRecords) != 23 {
		t.Fatalf("registry preset record 数 = %d, want 23", len(connectorPresetRecords))
	}
	for _, record := range connectorPresetRecords {
		want, ok := expectedByPreset[record.Code]
		if !ok {
			t.Fatalf("registry 出现未断言的 preset %q", record.Code)
		}
		got := toSet(record.Vocabulary)
		if !setsEqual(got, want) {
			t.Errorf("preset %q 完整词表与设计 §2.2 不相等", record.Code)
		}
	}
	knownModes := make(map[string]struct{})
	for _, lane := range capabilityDomainLanes {
		for _, mode := range lane {
			knownModes[mode] = struct{}{}
		}
	}
	for _, record := range connectorPresetRecords {
		for _, mode := range record.Vocabulary {
			if _, ok := knownModes[mode]; !ok {
				t.Errorf("preset %q 词表包含未知 mode %q", record.Code, mode)
			}
		}
	}
}

// TestPresetAuthStrategies 断言设计 §1.1 :58 的认证策略引用：
// 23 个 preset 的 AuthStrategyKey 非空且统一为 driver_defined
// （认证由各厂商/generic driver 实现，registry 不保留固定认证头策略）。
func TestPresetAuthStrategies(t *testing.T) {
	if len(connectorPresetRecords) != 23 {
		t.Fatalf("registry preset record 数 = %d, want 23", len(connectorPresetRecords))
	}
	for _, record := range connectorPresetRecords {
		if record.AuthStrategyKey == "" {
			t.Errorf("preset %q 的认证策略引用为空", record.Code)
			continue
		}
		if record.AuthStrategyKey != AuthStrategyDriverDefined {
			t.Errorf("preset %q 的认证策略引用 = %q, want %q", record.Code, record.AuthStrategyKey, AuthStrategyDriverDefined)
		}
	}
}

// TestDriverNarrowingRules 断言收窄规则：glm OpenAI、deepseek/glm anthropic、
// deepseek OpenAI 面（chat 对）收窄，xai 无独立窄词表（官方 xai-sdk-ts 覆盖
// Responses API 后回退宽词表），官方 anthropic 与 gemini native 保持完整词表；
// 账户类型维度已删除，收窄只由 preset 决定。
func TestDriverNarrowingRules(t *testing.T) {
	cases := []struct {
		name   string
		preset string
		want   []string
	}{
		{"glm general OpenAI 收窄", PresetGLMGeneralOpenAIV1, glmOpenAINarrowedVocabulary},
		{"deepseek anthropic 收窄", PresetDeepSeekAnthropicV1, messagesOnlyVocabulary},
		{"glm coding anthropic 收窄", PresetGLMCodingAnthropicV1, messagesOnlyVocabulary},
		{"xai OpenAI 无独立窄表（官方 Responses API 覆盖后回宽）", PresetXAIOpenAIV1, openAIVocabulary},
		{"deepseek OpenAI 面官方放宽（chat+responses）", PresetDeepSeekOpenAIV1, deepseekOpenAIVocabulary},
		{"官方 anthropic 完整词表", PresetAnthropicV1, anthropicVocabulary},
		{"gemini native 完整词表", PresetGeminiNativeV1Beta, geminiNativeVocabulary},
		{"moonshot OpenAI 面窄词表", PresetMoonshotOpenAIV1, moonshotOpenAIVocabulary},
		{"moonshot Anthropic 面窄词表", PresetMoonshotAnthropicV1, moonshotAnthropicVocabulary},
	}
	for _, tc := range cases {
		got := presetVocabulary(tc.preset)
		if !setsEqual(got, toSet(tc.want)) {
			t.Errorf("%s: presetVocabulary(%q) 与期望词表不相等", tc.name, tc.preset)
		}
	}
}

// TestAllowedModesIntersections 断言交集语义、排序输出与空交集返回空。
func TestAllowedModesIntersections(t *testing.T) {
	emptyCases := []struct {
		domain string
		preset string
	}{
		{DomainImage, PresetAnthropicV1},
		{DomainChat, PresetMiniMaxMedia},
		{DomainImage, PresetVolcengineOpenSpeech},
		{DomainImage, PresetGeminiNativeV1Beta},
		{DomainImage, PresetMoonshotOpenAIV1},
		{"unknown_domain", PresetGPTOpenAIV1},
		{DomainChat, "unknown_preset"},
	}
	for _, tc := range emptyCases {
		got := AllowedModes(tc.domain, tc.preset)
		if len(got) != 0 {
			t.Errorf("AllowedModes(%q, %q) = %v, want 空", tc.domain, tc.preset, got)
		}
	}
	positiveCases := []struct {
		name   string
		domain string
		preset string
		want   []string
	}{
		{"gemini native audio 交集", DomainAudio, PresetGeminiNativeV1Beta, []string{ModeAudioSpeech}},
		{"ark chat 交集（2026-12-01 官方放宽 responses 对）", DomainChat, PresetVolcengineArk, []string{ModeChatJSON, ModeChatSSE, ModeResponsesJSON, ModeResponsesSSE}},
		{"glm general chat 交集（2026-12-01 官方放宽 responses 对）", DomainChat, PresetGLMGeneralOpenAIV1, []string{ModeChatJSON, ModeChatSSE, ModeResponsesJSON, ModeResponsesSSE}},
		{"gpt chat 交集", DomainChat, PresetGPTOpenAIV1, []string{ModeChatJSON, ModeChatSSE, ModeResponsesJSON, ModeResponsesSSE}},
		{"xai chat 交集（2026-12-01 后补取证含 responses 对）", DomainChat, PresetXAIOpenAIV1, []string{ModeChatJSON, ModeChatSSE, ModeResponsesJSON, ModeResponsesSSE}},
		{"deepseek OpenAI chat 交集（2026-12-01 官方放宽 responses 对）", DomainChat, PresetDeepSeekOpenAIV1, []string{ModeChatJSON, ModeChatSSE, ModeResponsesJSON, ModeResponsesSSE}},
		{"xai image lane 不受 chat 收窄影响（2026-10-31 实测出图）", DomainImage, PresetXAIOpenAIV1, []string{ModeImagesJSON}},
		{"xai video lane 不受 chat 收窄影响", DomainVideo, PresetXAIOpenAIV1, []string{ModeVideoCreate, ModeVideoGet, ModeVideoContent, ModeVideoCancel}},
		{"anthropic OpenAI 兼容层 chat 交集", DomainChat, PresetAnthropicOpenAIV1, []string{ModeChatJSON, ModeChatSSE}},
		{"minimax OpenAI 对话档 chat 交集", DomainChat, PresetMiniMaxOpenAIV1, []string{ModeChatJSON, ModeChatSSE, ModeResponsesJSON, ModeResponsesSSE}},
		{"deepseek anthropic 交集", DomainChat, PresetDeepSeekAnthropicV1, []string{ModeMessagesJSON, ModeMessagesSSE}},
		{"moonshot OpenAI 面 4 mode", DomainChat, PresetMoonshotOpenAIV1, []string{ModeChatJSON, ModeChatSSE, ModeResponsesJSON, ModeResponsesSSE}},
		{"moonshot Anthropic 面 2 mode", DomainChat, PresetMoonshotAnthropicV1, []string{ModeMessagesJSON, ModeMessagesSSE}},
	}
	for _, tc := range positiveCases {
		got := AllowedModes(tc.domain, tc.preset)
		if !setsEqual(toSet(got), toSet(tc.want)) || len(got) != len(tc.want) {
			t.Errorf("%s: AllowedModes(%q, %q) = %v, want %v", tc.name, tc.domain, tc.preset, got, tc.want)
			continue
		}
		for i := 1; i < len(got); i++ {
			if got[i-1] >= got[i] {
				t.Errorf("%s: AllowedModes 返回未按升序排序: %v", tc.name, got)
				break
			}
		}
	}
}

// TestProtocolFaceDeclarations 锁定 chat 域协议面声明表与面词表：面不是协议族，
// 面锁定只收窄 mode；2026-12-01 官方文档放宽批后 Responses 面按官方文档
// 覆盖 deepseek/qwen/ark/glm，同日后补 xAI 取证批覆盖 xai。
func TestProtocolFaceDeclarations(t *testing.T) {
	expected := map[string][]string{
		PresetGPTOpenAIV1:            {ProtocolFaceChatCompletions, ProtocolFaceResponses},
		PresetMoonshotOpenAIV1:       {ProtocolFaceChatCompletions, ProtocolFaceResponses},
		PresetMoonshotAnthropicV1:    {ProtocolFaceMessages},
		PresetDeepSeekAnthropicV1:    {ProtocolFaceMessages},
		PresetGLMCodingAnthropicV1:   {ProtocolFaceMessages},
		PresetAnthropicV1:            {ProtocolFaceMessages},
		PresetAnthropicOpenAIV1:      {ProtocolFaceChatCompletions},
		PresetXAIOpenAIV1:            {ProtocolFaceChatCompletions, ProtocolFaceResponses},
		PresetDeepSeekOpenAIV1:       {ProtocolFaceChatCompletions, ProtocolFaceResponses},
		PresetGLMGeneralOpenAIV1:     {ProtocolFaceChatCompletions, ProtocolFaceResponses},
		PresetGeminiOpenAIChatV1Beta: {ProtocolFaceChatCompletions},
		PresetQwenDashScope:          {ProtocolFaceChatCompletions, ProtocolFaceResponses},
		PresetQwenAnthropicV1:        {ProtocolFaceMessages},
		PresetVolcengineArk:          {ProtocolFaceChatCompletions, ProtocolFaceResponses},
		PresetVolcengineAnthropicV1:  {ProtocolFaceMessages},
		PresetMiniMaxOpenAIV1:        {ProtocolFaceChatCompletions, ProtocolFaceResponses},
		PresetMiniMaxAnthropicV1:     {ProtocolFaceMessages},
		PresetGeminiNativeV1Beta:     {ProtocolFaceGenerateContent},
		// 2026-12-02 通用中转批：面声明与同族真实厂商一致。
		PresetGenericOpenAIV1:     {ProtocolFaceChatCompletions, ProtocolFaceResponses},
		PresetGenericAnthropicV1:  {ProtocolFaceMessages},
		PresetGenericGeminiV1Beta: {ProtocolFaceGenerateContent},
	}
	if len(protocolFacesByPreset) != len(expected) {
		t.Fatalf("面声明表覆盖 %d 个 preset, want %d", len(protocolFacesByPreset), len(expected))
	}
	for preset, wantFaces := range expected {
		gotFaces, ok := protocolFacesByPreset[preset]
		if !ok {
			t.Fatalf("面声明表缺少 chat preset %q", preset)
		}
		if !slices.Equal(gotFaces, wantFaces) {
			t.Errorf("preset %q 面声明 = %v, want %v", preset, gotFaces, wantFaces)
		}
		allowed := toSet(AllowedModes(DomainChat, preset))
		for _, face := range wantFaces {
			if !IsDeclaredProtocolFace(preset, face) {
				t.Errorf("preset %q 的声明面 %q 未通过 IsDeclaredProtocolFace", preset, face)
			}
			modes := ProtocolFaceModes(preset, face)
			if len(modes) == 0 {
				t.Errorf("协议面 %q 缺少 mode", face)
				continue
			}
			for _, mode := range modes {
				if _, ok := allowed[mode]; !ok {
					t.Errorf("preset %q 的面 %q mode %q 不在 AllowedModes 内", preset, face, mode)
				}
			}
		}
	}
	// 未声明/未知面必须 fail closed。
	if IsDeclaredProtocolFace(PresetGeminiOpenAIChatV1Beta, ProtocolFaceResponses) {
		t.Fatal("gemini_openai_chat 不得声明 Responses 面（官方兼容层无 Responses，正面证据）")
	}
	if IsDeclaredProtocolFace(PresetMiniMaxMedia, ProtocolFaceChatCompletions) {
		t.Fatal("minimax_media 无 chat 连接组合，不得声明 chat 协议面")
	}
	if IsDeclaredProtocolFace("unknown_preset", ProtocolFaceChatCompletions) {
		t.Fatal("未知 preset 不得命中任何协议面")
	}

	// 面 → 协议族与显示名。
	faceCases := []struct {
		face   string
		family string
		label  string
	}{
		{ProtocolFaceChatCompletions, ProtocolFamilyOpenAI, "Chat Completions"},
		{ProtocolFaceResponses, ProtocolFamilyOpenAI, "Responses"},
		{ProtocolFaceMessages, ProtocolFamilyAnthropic, "Messages"},
		{ProtocolFaceGenerateContent, ProtocolFamilyGemini, "Gemini GenerateContent"},
	}
	for _, tc := range faceCases {
		if got := ProtocolFamilyForFace(tc.face); got != tc.family {
			t.Errorf("ProtocolFamilyForFace(%q) = %q, want %q", tc.face, got, tc.family)
		}
		if got := ProtocolFaceLabel(tc.face); got != tc.label {
			t.Errorf("协议面 %q 显示名 = %q, want %q", tc.face, got, tc.label)
		}
		if got := ProtocolFaceDomain(tc.face); got != DomainChat {
			t.Errorf("chat 协议面 %q 所属域 = %q, want chat", tc.face, got)
		}
		if !IsProtocolFace(tc.face) {
			t.Errorf("chat 协议面 %q 必须是合法 protocol_face 值", tc.face)
		}
	}
	if got := ProtocolFamilyForFace("unknown"); got != "" {
		t.Errorf("未知协议面协议族 = %q, want 空", got)
	}

	// 面的完整能力集：单面档案选面不丢能力（anthropic 保留
	// message_token_counting，gemini 原生保留 interactions / count_tokens /
	// embed_content），多面档案只保留所选协议的 mode。
	modeCases := []struct {
		preset string
		face   string
		modes  []string
	}{
		{PresetGPTOpenAIV1, ProtocolFaceChatCompletions, []string{ModeChatJSON, ModeChatSSE}},
		{PresetGPTOpenAIV1, ProtocolFaceResponses, []string{ModeResponsesJSON, ModeResponsesSSE}},
		{PresetAnthropicV1, ProtocolFaceMessages, []string{ModeMessageTokenCounting, ModeMessagesJSON, ModeMessagesSSE}},
		{PresetDeepSeekAnthropicV1, ProtocolFaceMessages, []string{ModeMessagesJSON, ModeMessagesSSE}},
		{PresetGeminiNativeV1Beta, ProtocolFaceGenerateContent, []string{
			ModeCountTokens, ModeEmbedContent, ModeGenerateContentJSON, ModeGenerateContentSSE,
			ModeInteractionsJSON, ModeInteractionsSSE,
		}},
		{PresetXAIOpenAIV1, ProtocolFaceChatCompletions, []string{ModeChatJSON, ModeChatSSE}},
		{PresetXAIOpenAIV1, ProtocolFaceResponses, []string{ModeResponsesJSON, ModeResponsesSSE}},
		{PresetGPTOpenAIV1, ProtocolFaceMessages, nil},
		{PresetGPTOpenAIV1, ProtocolFaceVideo, nil},
	}
	for _, tc := range modeCases {
		got := ProtocolFaceModes(tc.preset, tc.face)
		if len(got) != 0 || len(tc.modes) != 0 {
			if !slices.Equal(got, tc.modes) {
				t.Errorf("ProtocolFaceModes(%q, %q) = %v, want %v", tc.preset, tc.face, got, tc.modes)
			}
		}
	}
	// 单面档案：面的能力集恒等于 preset 的 AllowedModes 全集。
	for _, preset := range []string{PresetAnthropicV1, PresetGeminiNativeV1Beta, PresetDeepSeekAnthropicV1} {
		faces := protocolFacesByPreset[preset]
		if len(faces) != 1 {
			t.Fatalf("preset %q 应为单面档案, got %v", preset, faces)
		}
		if got, want := ProtocolFaceModes(preset, faces[0]), AllowedModes(DomainChat, preset); !slices.Equal(got, want) {
			t.Errorf("单面档案 %q 选面不得丢能力：got %v, want %v", preset, got, want)
		}
	}
	if got := ProtocolFaceModes(PresetGPTOpenAIV1, "unknown"); len(got) != 0 {
		t.Errorf("未知协议面能力集 = %v, want 空", got)
	}
	if got := ProtocolFaceModes("unknown_preset", ProtocolFaceChatCompletions); len(got) != 0 {
		t.Errorf("未知 preset 能力集 = %v, want 空", got)
	}
	// 面的 SSE 形态必须是该面能力集内的模型测试形态；五域/未知面为空。
	for preset, faces := range map[string]map[string]string{
		PresetGPTOpenAIV1:        {ProtocolFaceChatCompletions: ModeChatSSE, ProtocolFaceResponses: ModeResponsesSSE},
		PresetAnthropicV1:        {ProtocolFaceMessages: ModeMessagesSSE},
		PresetGeminiNativeV1Beta: {ProtocolFaceGenerateContent: ModeGenerateContentSSE},
	} {
		for face, want := range faces {
			if got := ProtocolFaceSSEMode(face); got != want {
				t.Errorf("ProtocolFaceSSEMode(%q) = %q, want %q", face, got, want)
			}
			if !slices.Contains(ProtocolFaceModes(preset, face), want) {
				t.Errorf("面 %q 的 SSE 形态 %q 必须属于其在 %q 上的能力集", face, want, preset)
			}
		}
	}
	if ProtocolFaceSSEMode(DomainVideo) != "" || ProtocolFaceSSEMode("unknown") != "" {
		t.Error("五域/未知面没有 SSE 形态")
	}

	// 五域协议面：code = 域名，显示名为域中文名，所属域即自身；九值之外 fail closed。
	for domain, label := range protocolDomainFaceLabels {
		if !IsProtocolFace(domain) || ProtocolFaceLabel(domain) != label || ProtocolFaceDomain(domain) != domain {
			t.Errorf("五域协议面 %q 投影错误：label=%q domain=%q", domain, ProtocolFaceLabel(domain), ProtocolFaceDomain(domain))
		}
	}
	if IsProtocolFace("unknown") || ProtocolFaceLabel("unknown") != "" || ProtocolFaceDomain("unknown") != "" {
		t.Error("未知面必须 fail closed")
	}

	// 投影：chat 域按声明表顺序；五域单元素域名面；未知域/preset 空切片。
	if got := ProtocolFacesForPresetDomain(PresetGPTOpenAIV1, DomainChat); !slices.Equal(got, []ProtocolFace{
		{Code: ProtocolFaceChatCompletions, Label: "Chat Completions"},
		{Code: ProtocolFaceResponses, Label: "Responses"},
	}) {
		t.Errorf("gpt chat 面 = %v, want [Chat Responses]", got)
	}
	if got := ProtocolFacesForPresetDomain(PresetXAIOpenAIV1, DomainChat); !slices.Equal(got, []ProtocolFace{
		{Code: ProtocolFaceChatCompletions, Label: "Chat Completions"},
		{Code: ProtocolFaceResponses, Label: "Responses"},
	}) {
		t.Errorf("xai chat 面 = %v, want [Chat Responses]", got)
	}
	domainFaces := map[string]ProtocolFace{
		DomainVideo:     {Code: DomainVideo, Label: "视频"},
		DomainAudio:     {Code: DomainAudio, Label: "音频"},
		DomainImage:     {Code: DomainImage, Label: "图像"},
		DomainEmbedding: {Code: DomainEmbedding, Label: "向量"},
		DomainRerank:    {Code: DomainRerank, Label: "重排"},
	}
	for domain, wantFace := range domainFaces {
		for _, preset := range []string{PresetGPTOpenAIV1, PresetMiniMaxMedia, PresetGeminiNativeV1Beta} {
			got := ProtocolFacesForPresetDomain(preset, domain)
			if !slices.Equal(got, []ProtocolFace{wantFace}) {
				t.Errorf("preset %q 域 %q 面 = %v, want [%+v]", preset, domain, got, wantFace)
			}
		}
	}
	if got := ProtocolFacesForPresetDomain(PresetGPTOpenAIV1, "unknown_domain"); len(got) != 0 {
		t.Errorf("未知域面 = %v, want 空", got)
	}
	if got := ProtocolFacesForPresetDomain("unknown_preset", DomainChat); len(got) != 0 {
		t.Errorf("未知 preset 面 = %v, want 空", got)
	}
	if got := ProtocolFacesForPresetDomain(PresetMiniMaxMedia, DomainChat); len(got) != 0 {
		t.Errorf("无 chat 组合的 preset 面 = %v, want 空", got)
	}

	// 返回副本：修改投影结果不得影响 registry 内部声明。
	mutated := ProtocolFacesForPresetDomain(PresetGPTOpenAIV1, DomainChat)
	mutated[0].Code = "MUTATED"
	if got := ProtocolFacesForPresetDomain(PresetGPTOpenAIV1, DomainChat)[0].Code; got != ProtocolFaceChatCompletions {
		t.Fatalf("ProtocolFacesForPresetDomain 必须返回副本，内部声明被修改为 %q", got)
	}
}

// TestPresetDefaultBaseURLs 断言 nullable default_base_url 20 值表：
// preset record 字段逐值精确匹配；十家真实厂商的 20 个 preset 均有固定上游地址；
// canonical JSON 中 chat preset 的 defaultBaseUrl 逐值精确匹配（标量按
// canonical bytes 原样写入，不参与排序）。
func TestPresetDefaultBaseURLs(t *testing.T) {
	// 2026-10 上游 Base URL 版本根语义 v2（R9）：default_base_url 一律是
	// 版本根形态——deepseek_openai_v1（/v1）、deepseek_anthropic_v1
	//（/anthropic/v1）、glm_coding_anthropic_v1（/api/anthropic/v1）、
	// volcengine_ark（/api/v3）、gemini_native_v1beta（/v1beta）、
	// minimax_media（/v1）六处由服务根改写为版本根；2026-12-01 官方文档
	// 放宽批新档同口径（volcengine_anthropic /api/compatible/v1、
	// qwen_anthropic /apps/anthropic/v1、minimax 对话两档 /v1 与
	// /anthropic/v1）；2026-12-06 用户裁决废除 qwen_dashscope 的 R6 origin
	// 特例，preset 级缺省收敛为对话/向量档 compatible-mode 版本根（重排/
	// 视频/音频档 api/v1 版本根按域投影，见 PresetDefaultBaseURLForDomain）。
	expected := map[string]string{
		PresetGPTOpenAIV1:            "https://api.openai.com/v1",
		PresetXAIOpenAIV1:            "https://api.x.ai/v1",
		PresetDeepSeekOpenAIV1:       "https://api.deepseek.com/v1",
		PresetDeepSeekAnthropicV1:    "https://api.deepseek.com/anthropic/v1",
		PresetAnthropicV1:            "https://api.anthropic.com/v1",
		PresetAnthropicOpenAIV1:      "https://api.anthropic.com/v1",
		PresetGeminiOpenAIChatV1Beta: "https://generativelanguage.googleapis.com/v1beta/openai",
		PresetGeminiNativeV1Beta:     "https://generativelanguage.googleapis.com/v1beta",
		PresetGLMGeneralOpenAIV1:     "https://open.bigmodel.cn/api/paas/v4",
		PresetGLMCodingAnthropicV1:   "https://open.bigmodel.cn/api/anthropic/v1",
		PresetMiniMaxMedia:           "https://api.minimax.chat/v1",
		PresetMiniMaxOpenAIV1:        "https://api.minimax.cn/v1",
		PresetMiniMaxAnthropicV1:     "https://api.minimax.cn/anthropic/v1",
		PresetVolcengineArk:          "https://ark.cn-beijing.volces.com/api/v3",
		PresetVolcengineOpenSpeech:   "https://openspeech.bytedance.com",
		PresetVolcengineAnthropicV1:  "https://ark.cn-beijing.volces.com/api/compatible/v1",
		PresetQwenDashScope:          "https://dashscope.aliyuncs.com/compatible-mode/v1",
		PresetQwenAnthropicV1:        "https://dashscope.aliyuncs.com/apps/anthropic/v1",
		PresetMoonshotOpenAIV1:       "https://api.moonshot.cn/v1",
		PresetMoonshotAnthropicV1:    "https://api.moonshot.cn/anthropic/v1",
		// 2026-12-02 通用中转批：Base URL 由用户自填（站点根），无注册默认值。
		PresetGenericOpenAIV1:     "",
		PresetGenericAnthropicV1:  "",
		PresetGenericGeminiV1Beta: "",
	}
	if len(expected) != 23 {
		t.Fatalf("default_base_url 断言覆盖 %d 个 preset, want 23", len(expected))
	}
	for _, record := range connectorPresetRecords {
		want, ok := expected[record.Code]
		if !ok {
			t.Fatalf("registry 出现未断言的 preset %q", record.Code)
		}
		if record.DefaultBaseURL != want {
			t.Errorf("preset %q 的 DefaultBaseURL = %q, want %q", record.Code, record.DefaultBaseURL, want)
		}
	}

	// canonical JSON 逐元素断言：defaultBaseUrl 按 preset 精确匹配；十家真实
	// 厂商非 null，generic 三档为用户自填空默认值（JSON null）。2026-11-21 五域
	// 退役批起单 mode 清单只展开 chat 域组合：minimax_media 与
	// volcengine_openspeech 两个纯媒体 preset 无 chat 连接组合，不再出现在
	// canonical JSON 中。
	var elements []registryFingerprintElement
	if err := json.Unmarshal([]byte(registryCanonicalJSON), &elements); err != nil {
		t.Fatalf("canonical JSON 反序列化失败: %v", err)
	}
	if len(elements) != 72 {
		t.Fatalf("canonical JSON 元素数 = %d, want 72", len(elements))
	}
	checked := make(map[string]int, 23)
	for _, element := range elements {
		want, ok := expected[element.Preset]
		if !ok {
			t.Fatalf("canonical JSON 出现未断言的 preset %q", element.Preset)
		}
		switch {
		case want == "":
			if element.DefaultBaseURL != nil {
				t.Errorf("preset %q 的 canonical defaultBaseUrl = %q, want null（通用账户用户自填）", element.Preset, *element.DefaultBaseURL)
			}
		case element.DefaultBaseURL == nil:
			t.Errorf("preset %q 的 canonical defaultBaseUrl = null, want %q", element.Preset, want)
		case *element.DefaultBaseURL != want:
			t.Errorf("preset %q 的 canonical defaultBaseUrl = %q, want %q", element.Preset, *element.DefaultBaseURL, want)
		}
		checked[element.Preset]++
	}
	if len(checked) != 21 {
		t.Fatalf("canonical JSON 覆盖 %d 个 preset, want 21", len(checked))
	}
	// chat 域组合覆盖的 18 个 preset 必须全部出现在 canonical JSON；
	// 纯媒体 preset（minimax_media / volcengine_openspeech）无 chat 组合，
	// 不得再出现。
	for _, preset := range testPresets {
		hasChatCombo := false
		for _, combo := range AllowedConnectorCombos() {
			if combo.Preset == preset && combo.Domain == DomainChat {
				hasChatCombo = true
				break
			}
		}
		if hasChatCombo && checked[preset] == 0 {
			t.Errorf("canonical JSON 缺少 preset %q 的元素", preset)
		}
		if !hasChatCombo && checked[preset] != 0 {
			t.Errorf("纯媒体/无 chat 组合的 preset %q 不应出现在 canonical JSON（%d 个元素）", preset, checked[preset])
		}
	}
}

// TestPresetDefaultBaseURLAccessor 断言导出访问器 PresetDefaultBaseURL 与
// record 字段同源：20 个 preset 逐值一致，未知 preset 返回空串。
func TestPresetDefaultBaseURLAccessor(t *testing.T) {
	for _, record := range connectorPresetRecords {
		if got := PresetDefaultBaseURL(record.Code); got != record.DefaultBaseURL {
			t.Errorf("PresetDefaultBaseURL(%q) = %q, want %q", record.Code, got, record.DefaultBaseURL)
		}
	}
	if len(connectorPresetRecords) != 23 {
		t.Fatalf("registry preset 数 = %d, want 23", len(connectorPresetRecords))
	}
	if got := PresetDefaultBaseURL("no_such_preset"); got != "" {
		t.Errorf("未知 preset 应返回空串, got %q", got)
	}
}

// TestPresetDefaultBaseURLForDomain 断言按域能力投影的缺省 base_url
//（2026-12-06 用户裁决废除 qwen_dashscope 的 R6 origin 特例）：qwen 六域中
// 对话/向量档 = compatible-mode 版本根，重排/视频/音频档 = api/v1 版本根；
// 其余 preset 与未知域回落 preset 级 PresetDefaultBaseURL；未知 preset 返回
// 空串。
func TestPresetDefaultBaseURLForDomain(t *testing.T) {
	const compatibleModeRoot = "https://dashscope.aliyuncs.com/compatible-mode/v1"
	const nativeRoot = "https://dashscope.aliyuncs.com/api/v1"
	wantByDomain := map[string]string{
		DomainChat:      compatibleModeRoot,
		DomainEmbedding: compatibleModeRoot,
		DomainVideo:     nativeRoot,
		DomainAudio:     nativeRoot,
		DomainRerank:    nativeRoot,
	}
	for _, domain := range []string{DomainChat, DomainEmbedding, DomainVideo, DomainAudio, DomainRerank, DomainImage} {
		got := PresetDefaultBaseURLForDomain(PresetQwenDashScope, domain)
		want, projected := wantByDomain[domain]
		if !projected {
			// qwen_dashscope 无 image 组合：未知域回落 preset 级缺省
			//（compatible-mode 版本根）。
			want = compatibleModeRoot
		}
		if got != want {
			t.Errorf("PresetDefaultBaseURLForDomain(%q, %q) = %q, want %q", PresetQwenDashScope, domain, got, want)
		}
	}
	// 非 qwen preset 回落 preset 级缺省：逐 preset 与 PresetDefaultBaseURL 同源。
	for _, record := range connectorPresetRecords {
		if record.Code == PresetQwenDashScope {
			continue
		}
		for _, domain := range []string{DomainChat, DomainEmbedding, DomainVideo, DomainAudio, DomainRerank, DomainImage, "unknown_domain"} {
			if got := PresetDefaultBaseURLForDomain(record.Code, domain); got != PresetDefaultBaseURL(record.Code) {
				t.Errorf("PresetDefaultBaseURLForDomain(%q, %q) = %q, want 回落 preset 级 %q", record.Code, domain, got, PresetDefaultBaseURL(record.Code))
			}
		}
	}
	// 未知 preset 返回空串（与 PresetDefaultBaseURL 同口径）。
	for _, domain := range []string{DomainChat, DomainVideo, "unknown_domain"} {
		if got := PresetDefaultBaseURLForDomain("no_such_preset", domain); got != "" {
			t.Errorf("未知 preset 应返回空串, got %q（domain=%s）", got, domain)
		}
	}
}

// TestRegistryFingerprint 断言 fingerprint 稳定、64 位小写 hex，
// 且 canonical JSON 为 72 元素（chat 域单 mode 组合）紧凑数组、nullable 字段
// 输出 JSON null。
func TestRegistryFingerprint(t *testing.T) {
	first := RegistryFingerprint()
	second := RegistryFingerprint()
	if first != second {
		t.Fatalf("RegistryFingerprint() 两次调用不一致: %q vs %q", first, second)
	}
	if len(first) != 64 {
		t.Fatalf("fingerprint 长度 = %d, want 64", len(first))
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(first) {
		t.Fatalf("fingerprint 不是 64 位小写 hex: %q", first)
	}
	// 2026-12-06 qwen_dashscope 去 R6 origin 特例批（操作模板与探针去服务根
	// 前缀、default_base_url 收敛 compatible-mode 版本根）重算的钉值。registry
	// tuple、词表、模板或 default_base_url 任何变化都必须同次重算本值并同步
	// 设计文档，不得只改期望值放行。
	const expectedFingerprint = "43f14a12306a3f470fd542518d6bbbb10c468d4559b97cf700afa44cca297511"
	if first != expectedFingerprint {
		t.Fatalf("RegistryFingerprint() = %q, want %q", first, expectedFingerprint)
	}
	if !strings.HasPrefix(registryCanonicalJSON, `[{"driver":"`) {
		t.Fatalf("canonical JSON 首元素字段顺序不符合设计固定格式: %q", registryCanonicalJSON[:min(len(registryCanonicalJSON), 32)])
	}
	if strings.ContainsAny(registryCanonicalJSON, "\t\r\n") {
		t.Fatalf("canonical JSON 含缩进或换行，违反紧凑分隔要求")
	}
	// 紧凑分隔指 JSON 结构分隔符后无空格；模板值内部的空格（METHOD 与 path 之间）合法。
	if strings.Contains(registryCanonicalJSON, ", ") || strings.Contains(registryCanonicalJSON, ": ") {
		t.Fatalf("canonical JSON 的结构分隔符后含空格，违反紧凑分隔要求")
	}
	if got := strings.Count(registryCanonicalJSON, `{"driver":"`); got != 72 {
		t.Fatalf("canonical JSON 元素数 = %d, want 72", got)
	}
	// 十家真实厂商均有 vendor，删除 generic_http 后 canonical JSON 不得再出现 vendor null。
	if strings.Contains(registryCanonicalJSON, `"vendor":null`) {
		t.Fatalf("canonical JSON 仍含 vendor null，说明 registry 混入未绑定真实厂商的行")
	}
	// 2026-11-21 五域退役批：单 mode 清单只含 chat 组合，全部挂在有协议面的
	// preset 上（两个纯媒体 preset 无 chat 连接组合，不再进入 canonical JSON），
	// surface null 随之不再出现——出现即说明混入了非 chat 域展开。
	if strings.Contains(registryCanonicalJSON, `"surface":null`) {
		t.Fatalf("canonical JSON 出现 surface null，说明单 mode 清单混入了纯媒体 preset（五域退役后仅 chat 域展开）")
	}
	// defaultBaseUrl 是标量尾字段：每元素恰一次且其后不得再有任何字段（设计
	// :56/:81；不能按 } 切分——模板值含 {id}/{model} 占位符，故用正则断言尾位；
	// generic 三 preset 输出 null，逐值精确断言见 TestPresetDefaultBaseURLs）。
	if got := strings.Count(registryCanonicalJSON, `"defaultBaseUrl":`); got != 72 {
		t.Fatalf("canonical JSON defaultBaseUrl 出现次数 = %d, want 72", got)
	}
	if trailingFieldPattern.MatchString(registryCanonicalJSON) {
		t.Fatalf("canonical JSON 存在 defaultBaseUrl 之后仍有字段或元素未以 defaultBaseUrl 收尾")
	}
	t.Logf("registry fingerprint = %s", first)
}

// TestRegistryInternalConsistency 复核 driver/preset record、组合行、组合清单与
// 单 mode 清单之间的引用闭合和格式约束。
func TestRegistryInternalConsistency(t *testing.T) {
	seenDrivers := make(map[string]bool)
	for _, record := range connectorDriverRecords {
		if seenDrivers[record.Code] {
			t.Fatalf("driver record 重复: %q", record.Code)
		}
		seenDrivers[record.Code] = true
		if record.Vendor == "" {
			t.Errorf("driver %q 的 vendor 不能为空（registry 只注册真实厂商）", record.Code)
		}
		if record.CredentialSchemaKey == "" {
			t.Errorf("driver %q 的凭据键为空", record.Code)
		} else if record.CredentialSchemaKey != record.Code+".api_key" {
			t.Errorf("driver %q 凭据键 %q 不满足 driver.api_key 格式", record.Code, record.CredentialSchemaKey)
		}
	}
	if len(seenDrivers) != 11 {
		t.Fatalf("driver record 数 = %d, want 11", len(seenDrivers))
	}

	templatePattern := regexp.MustCompile(`^[A-Z]+ /`)
	seenPresets := make(map[string]bool)
	knownModes := make(map[string]struct{})
	for _, lane := range capabilityDomainLanes {
		for _, mode := range lane {
			knownModes[mode] = struct{}{}
		}
	}
	for _, record := range connectorPresetRecords {
		if seenPresets[record.Code] {
			t.Fatalf("preset record 重复: %q", record.Code)
		}
		seenPresets[record.Code] = true
		if record.URLBuilderKey != record.Code {
			t.Errorf("preset %q 的 URL builder key 必须等于 preset code", record.Code)
		}
		if record.Surface != "" && record.Surface != SurfaceOpenAIV1 && record.Surface != SurfaceAnthropicV1 && record.Surface != SurfaceGeminiV1Beta {
			t.Errorf("preset %q 的协议面 %q 非法", record.Code, record.Surface)
		}
		if len(record.AllowedBasePathSuffixes) == 0 {
			t.Errorf("preset %q 的 allowed_base_path_suffixes 为空", record.Code)
		}
		for _, suffix := range record.AllowedBasePathSuffixes {
			if suffix != "" && !strings.HasPrefix(suffix, "/") {
				t.Errorf("preset %q 的 suffix %q 必须为空串或以 / 开头", record.Code, suffix)
			}
		}
		if len(record.OperationPathTemplates) == 0 {
			t.Errorf("preset %q 的 operation_path_templates 为空（至少 1 条）", record.Code)
		}
		for _, template := range record.OperationPathTemplates {
			if !templatePattern.MatchString(template) {
				t.Errorf("preset %q 的模板 %q 不满足 METHOD /path 格式", record.Code, template)
			}
		}
		for _, mode := range record.Vocabulary {
			if _, ok := knownModes[mode]; !ok {
				t.Errorf("preset %q 词表包含未知 mode %q", record.Code, mode)
			}
		}
	}
	if len(seenPresets) != 23 {
		t.Fatalf("preset record 数 = %d, want 23", len(seenPresets))
	}

	// 组合行引用闭合：driver/preset 无孤儿记录；组合只由 driver、preset、
	// domain 三维决定，不再有账户类型/oauth 维度。
	referencedDrivers := make(map[string]bool)
	referencedPresets := make(map[string]bool)
	for _, row := range connectorComboRows {
		if _, ok := connectorDriverRecordIndex[row.Driver]; !ok {
			t.Fatalf("组合行引用未注册 driver %q", row.Driver)
		}
		if _, ok := connectorPresetRecordIndex[row.Preset]; !ok {
			t.Fatalf("组合行引用未注册 preset %q", row.Preset)
		}
		referencedDrivers[row.Driver] = true
		referencedPresets[row.Preset] = true
	}
	for _, driver := range testDriverCodes {
		if !referencedDrivers[driver] {
			t.Errorf("driver record %q 未被任何组合行引用", driver)
		}
	}
	for _, preset := range testPresets {
		if !referencedPresets[preset] {
			t.Errorf("preset record %q 未被任何组合行引用", preset)
		}
	}

	// 组合清单：无重复、身份投影与 record 一致、协议族由 preset 派生。
	keySet := make(map[string]struct{})
	for _, combo := range AllowedConnectorCombos() {
		key := connectorComboKey(combo.Driver, combo.Preset, combo.Domain)
		if _, dup := keySet[key]; dup {
			t.Fatalf("连接组合重复: %s", key)
		}
		keySet[key] = struct{}{}
		driver := connectorDriverRecordIndex[combo.Driver]
		preset := connectorPresetRecordIndex[combo.Preset]
		if combo.Vendor != driver.Vendor {
			t.Errorf("组合 %s 的 vendor 投影与 driver record 不一致", key)
		}
		if combo.Surface != preset.Surface {
			t.Errorf("组合 %s 的 surface 投影与 preset record 不一致", key)
		}
		wantFamily, ok := ProtocolFamilyForPreset(combo.Preset)
		if !ok || combo.ProtocolFamily != wantFamily {
			t.Errorf("组合 %s 的 protocolFamily = %q, want %q（由 preset Surface 派生）", key, combo.ProtocolFamily, wantFamily)
		}
		if !IsAllowedConnectorCombo(combo.Driver, combo.Preset, combo.Domain) {
			t.Errorf("组合 %s 未通过判定索引", key)
		}
	}

	// 单 mode 清单：无重复、mode 属于域 lane 且属于该组合的 AllowedModes。
	modeKeySet := make(map[string]struct{})
	for _, modeCombo := range AllowedEndpointModeCombos() {
		modeKey := connectorComboKey(modeCombo.Driver, modeCombo.Preset, modeCombo.Domain) + "\x00" + modeCombo.Mode
		if _, dup := modeKeySet[modeKey]; dup {
			t.Fatalf("单 mode 组合重复: %s", modeKey)
		}
		modeKeySet[modeKey] = struct{}{}
		if !stringSliceContains(capabilityDomainLanes[modeCombo.Domain], modeCombo.Mode) {
			t.Errorf("单 mode 组合 %s 的 mode %q 不属于域 lane", modeKey, modeCombo.Mode)
		}
		allowed := AllowedModes(modeCombo.Domain, modeCombo.Preset)
		if !stringSliceContains(allowed, modeCombo.Mode) {
			t.Errorf("单 mode 组合 %s 不在 AllowedModes 结果中", modeKey)
		}
		preset := connectorPresetRecordIndex[modeCombo.Preset]
		if !setsEqual(toSet(modeCombo.AllowedBaseSuffixes), toSet(preset.AllowedBasePathSuffixes)) {
			t.Errorf("单 mode 组合 %s 的 suffix 副本与 preset record 不一致", modeKey)
		}
		if !setsEqual(toSet(modeCombo.OperationTemplates), toSet(preset.OperationPathTemplates)) {
			t.Errorf("单 mode 组合 %s 的 template 副本与 preset record 不一致", modeKey)
		}
	}

	// 公共协议面模板家族：文本 preset 精确使用公共清单；媒体 preset 精确使用
	// 媒体协议契约清单（逐条章节来源见下方断言注释）。模板自上游 Base URL
	// 版本根语义 v2（R2）起不含版本前缀——版本段（/v1、/v1beta、/api/v3）
	// 属于 base_url 版本根；qwen_dashscope 自 2026-12-06 用户裁决起同样去
	// 服务根前缀（废除 R6 origin 特例，base_url 统一版本根语义）。
	openAITemplateSet := toSet(openAIOperationTemplates)
	for _, preset := range []string{
		PresetGPTOpenAIV1, PresetXAIOpenAIV1,
		PresetDeepSeekOpenAIV1, PresetGLMGeneralOpenAIV1,
	} {
		if !setsEqual(toSet(connectorPresetRecordIndex[preset].OperationPathTemplates), openAITemplateSet) {
			t.Errorf("preset %q 必须精确使用 OpenAI 公共 16 条模板", preset)
		}
	}
	anthropicTemplateSet := toSet(anthropicOperationTemplates)
	for _, preset := range []string{
		PresetDeepSeekAnthropicV1, PresetAnthropicV1, PresetGLMCodingAnthropicV1,
	} {
		if !setsEqual(toSet(connectorPresetRecordIndex[preset].OperationPathTemplates), anthropicTemplateSet) {
			t.Errorf("preset %q 必须精确使用 Anthropic 公共 2 条模板", preset)
		}
	}
	geminiTemplateSet := toSet(geminiNativeOperationTemplates)
	for _, preset := range []string{PresetGeminiNativeV1Beta} {
		if !setsEqual(toSet(connectorPresetRecordIndex[preset].OperationPathTemplates), geminiTemplateSet) {
			t.Errorf("preset %q 必须精确使用 Gemini native 公共 8 条模板", preset)
		}
	}
	if !setsEqual(toSet(connectorPresetRecordIndex[PresetGeminiOpenAIChatV1Beta].OperationPathTemplates), toSet([]string{"POST /chat/completions"})) {
		t.Errorf("preset %q 只应注册 chat completions 模板", PresetGeminiOpenAIChatV1Beta)
	}
	// 2026-11-30 Kimi/moonshot：两条 preset 使用窄模板清单，不得复用公共宽
	// 清单（OpenAI 16 条 / Anthropic 2 条），也不得登记 count_tokens。
	moonshotOpenAITemplates := connectorPresetRecordIndex[PresetMoonshotOpenAIV1].OperationPathTemplates
	if !setsEqual(toSet(moonshotOpenAITemplates), toSet(moonshotOpenAIOperationTemplates)) || len(moonshotOpenAITemplates) != 2 {
		t.Errorf("preset %q 模板 = %v, want 窄清单 %v", PresetMoonshotOpenAIV1, moonshotOpenAITemplates, moonshotOpenAIOperationTemplates)
	}
	moonshotAnthropicTemplates := connectorPresetRecordIndex[PresetMoonshotAnthropicV1].OperationPathTemplates
	if !setsEqual(toSet(moonshotAnthropicTemplates), toSet(moonshotAnthropicOperationTemplates)) || len(moonshotAnthropicTemplates) != 1 {
		t.Errorf("preset %q 模板 = %v, want 窄清单 %v", PresetMoonshotAnthropicV1, moonshotAnthropicTemplates, moonshotAnthropicOperationTemplates)
	}
	// 媒体 preset 模板精确清单（docs/functions/媒体上游协议契约与Mock上游规格.md
	// 章节逐条注明，版本前缀随 R2 归属 base_url 版本根）：minimax §8.1 视频 +
	// §8.2 TTS；ark §9.1 视频创建与轮询；openspeech §9.2 TTS + 长转写
	// submit/query（无取消端点）；qwen §11 录音识别 + §10.1 万相视频 + 两域
	// 共用 DashScope 轮询 + OpenAI 兼容模式 chat（2026-12-06 用户裁决废除 R6
	// origin 特例，模板统一去服务根前缀）。
	mediaTemplateSets := map[string][]string{
		PresetMiniMaxMedia: {
			"POST /video_generation",
			"GET /query/video_generation",
			"POST /t2a_v2",
		},
		PresetVolcengineArk: {
			"POST /contents/generations/tasks",
			"GET /contents/generations/tasks/{id}",
			"POST /images/generations",
		},
		PresetVolcengineOpenSpeech: {
			"POST /tts/create",
			"POST /auc/bigmodel/submit",
			"POST /auc/bigmodel/query",
		},
		PresetQwenDashScope: {
			"POST /chat/completions",
			// 2026-12-01 放宽批：chat 同版本根 Responses 面。
			"POST /responses",
			"POST /embeddings",
			"POST /services/audio/asr/transcription",
			"POST /services/aigc/video-generation/video-synthesis",
			"POST /services/rerank/text-rerank/text-rerank",
			"GET /tasks/{task_id}",
		},
	}
	for _, preset := range []string{PresetMiniMaxMedia, PresetVolcengineArk, PresetVolcengineOpenSpeech, PresetQwenDashScope} {
		want := mediaTemplateSets[preset]
		got := connectorPresetRecordIndex[preset].OperationPathTemplates
		if !setsEqual(toSet(got), toSet(want)) || len(got) != len(want) {
			t.Errorf("媒体 preset %q 模板 = %v, want 契约精确清单 %v", preset, got, want)
		}
	}
}

// TestBasePathValidationTemplates 断言凭据域路径校验数据源（R8）：三个公共
// 协议面已去版本前缀模板的并集副本，共 16+2+8=26 条，不包含 qwen 媒体/重排
// 模板。
func TestBasePathValidationTemplates(t *testing.T) {
	union := BasePathValidationTemplates()
	if len(union) != 26 {
		t.Fatalf("BasePathValidationTemplates() = %d 条, want 26", len(union))
	}
	want := toSet(append(append(append([]string{}, openAIOperationTemplates...), anthropicOperationTemplates...), geminiNativeOperationTemplates...))
	if !setsEqual(toSet(union), want) {
		t.Fatalf("BasePathValidationTemplates() 与三协议面并集不一致")
	}
	if !stringSliceContains(union, "POST /chat/completions") || !stringSliceContains(union, "POST /messages") || !stringSliceContains(union, "POST /models/{model}:generateContent") {
		t.Fatalf("并集应包含三个协议面去版本前缀后的代表模板")
	}
	// 返回副本：修改返回值不得影响 registry 内部数据。
	union[0] = "MUTATED"
	if !setsEqual(toSet(BasePathValidationTemplates()), want) {
		t.Fatalf("BasePathValidationTemplates() 必须返回副本，内部数据被修改")
	}
}

// TestConnectivityProbeCoverage 锁定「每个可探测的连接测试形态都有探测规格」：
// 遍历 registry 全部允许组合与 AllowedModes，凡不属于 10 个真实对话生成形态的
// mode 都必须能查到 ConnectorConnectivityProbe（2026-11-21 五域退役批：五域
// 不再声明 modes，探测规格按域 lane 形态集选型，覆盖断言不变）。新增
// preset/mode 时若漏登记，账户会出现“可保存但人工测试/后台探测永远无规格”
// 的静默死路。
func TestConnectivityProbeCoverage(t *testing.T) {
	modelTestModes := map[string]bool{
		"chat_json": true, "chat_sse": true,
		"responses_json": true, "responses_sse": true,
		"messages_json": true, "messages_sse": true,
		"generate_content_json": true, "generate_content_sse": true,
		"interactions_json": true, "interactions_sse": true,
	}
	for _, combo := range AllowedConnectorCombos() {
		for _, mode := range AllowedModes(combo.Domain, combo.Preset) {
			if modelTestModes[mode] {
				continue
			}
			spec, ok := ConnectivityProbeForPreset(combo.Preset, mode)
			if !ok {
				t.Errorf("preset %q mode %q 缺少连通性探测规格（组合 %+v）", combo.Preset, mode, combo)
				continue
			}
			if !strings.HasPrefix(spec.PathTemplate, "/") {
				t.Errorf("preset %q mode %q 探测路径必须以 / 开头：%q", combo.Preset, mode, spec.PathTemplate)
			}
			for _, code := range spec.ExpectedRejectionStatus {
				if code == 401 || code == 403 {
					t.Errorf("preset %q mode %q 不得把认证失败码 %d 列为预期拒绝", combo.Preset, mode, code)
				}
			}
		}
	}
}

// TestConnectivityProbePathsMatchOperationTemplates 锁定探测路径来源：
// 每个 preset 的连通性探测 PathTemplate 必须命中自己的 OperationPathTemplates；
// 仅允许已登记的服务根前缀例外（火山 OpenSpeech 固定语音域 /api/v3），且
// 去前缀后仍须精确命中模板。例外必须被实际使用，避免清单腐化。
func TestConnectivityProbePathsMatchOperationTemplates(t *testing.T) {
	placeholder := regexp.MustCompile(`\{[a-z_]+\}`)
	normalize := func(value string) string {
		return placeholder.ReplaceAllString(strings.TrimSpace(value), "{*}")
	}
	prefixExceptions := map[string]string{
		PresetVolcengineOpenSpeech: "/api/v3",
	}
	usedPrefix := map[string]bool{}
	for _, record := range connectorPresetRecords {
		templates := map[string]bool{}
		for _, template := range record.OperationPathTemplates {
			templates[normalize(template)] = true
		}
		for _, spec := range connectivityProbesByPreset[record.Code] {
			for _, name := range placeholder.FindAllString(spec.PathTemplate, -1) {
				if name != "{probe_id}" && name != "{model}" {
					t.Errorf("preset %q mode %q 探测路径含未登记占位符 %s", record.Code, spec.EndpointMode, name)
				}
			}
			key := normalize(spec.Method + " " + spec.PathTemplate)
			if templates[key] {
				continue
			}
			if prefix, ok := prefixExceptions[record.Code]; ok && strings.HasPrefix(spec.PathTemplate, prefix+"/") {
				stripped := normalize(spec.Method + " " + strings.TrimPrefix(spec.PathTemplate, prefix))
				if templates[stripped] {
					usedPrefix[record.Code] = true
					continue
				}
			}
			t.Errorf("preset %q mode %q 探测路径 %q 不在该 preset 的操作模板内，也未命中已登记前缀例外", record.Code, spec.EndpointMode, spec.Method+" "+spec.PathTemplate)
		}
	}
	for preset := range prefixExceptions {
		if !usedPrefix[preset] {
			t.Errorf("preset %q 的路径前缀例外没有任何探针使用，需删除或修正", preset)
		}
	}
}

// TestVolcengineAUCProbeHeaders 锁定豆包录音文件识别 AUC 的协议必需头：
// 只带 X-Api-Key 会让上游返回 200 + 业务错误，连接测试误判为有效。
func TestVolcengineAUCProbeHeaders(t *testing.T) {
	for _, mode := range []string{ModeAudioTranscriptionJSON, ModeAudioJobCreate, ModeAudioJobGet, ModeAudioJobContent, ModeAudioJobCancel} {
		spec, ok := ConnectivityProbeForPreset(PresetVolcengineOpenSpeech, mode)
		if !ok {
			t.Fatalf("缺少原告 AUC 探测规格：%s", mode)
		}
		if spec.ExtraHeaders["X-Api-Resource-Id"] != "volc.seedasr.auc" ||
			spec.ExtraHeaders["X-Api-Request-Id"] != "{uuid}" ||
			spec.ExtraHeaders["X-Api-Sequence"] != "-1" {
			t.Fatalf("mode %s AUC 协议头不完整：%v", mode, spec.ExtraHeaders)
		}
		if spec.AuthHeaderName != "X-Api-Key" || spec.AuthTokenCredentialKey != "speech_token" {
			t.Fatalf("mode %s AUC 认证头应复用 speech_token：%+v", mode, spec)
		}
	}
}
