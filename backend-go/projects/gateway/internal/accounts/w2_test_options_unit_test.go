package accounts

// W2 手动测试选项纯函数与 Store 读取单测：endpoint-mode 运行时归一、模型
// 映射解析、目录候选合并、查询参数归一与可用性 gate（test_options_service.go
// 与 test_dispatch_routes.go 的无副作用分支）。HTTP handler 链路另见
// w2_test_dispatch_test.go。

import (
	"context"
	"testing"
	"time"
)

func TestW2NormalizeManualTestOptionsQuery(t *testing.T) {
	cases := []struct {
		name    string
		query   map[string][]string
		want    ManualTestOptionsQuery
		message string
	}{
		{"默认", map[string][]string{}, ManualTestOptionsQuery{Limit: 50}, ""},
		{"keyword 去空白", map[string][]string{"keyword": {"  gpt  "}}, ManualTestOptionsQuery{Keyword: "gpt", Limit: 50}, ""},
		{"limit 下界", map[string][]string{"limit": {"1"}}, ManualTestOptionsQuery{Limit: 1}, ""},
		{"limit 上界", map[string][]string{"limit": {"50"}}, ManualTestOptionsQuery{Limit: 50}, ""},
		{"limit 为零", map[string][]string{"limit": {"0"}}, ManualTestOptionsQuery{}, "limit 必须是 1 到 50 的整数"},
		{"limit 超界", map[string][]string{"limit": {"51"}}, ManualTestOptionsQuery{}, "limit 必须是 1 到 50 的整数"},
		{"limit 非数字", map[string][]string{"limit": {"1a"}}, ManualTestOptionsQuery{}, "limit 必须是 1 到 50 的整数"},
		{"selectedIds 去重与拆分", map[string][]string{"selectedIds": {"a,b", "b", " c "}},
			ManualTestOptionsQuery{Limit: 50, SelectedIDs: []string{"a", "b", "c"}}, ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, message := NormalizeManualTestOptionsQuery(testCase.query)
			if message != testCase.message {
				t.Fatalf("消息不一致：%q != %q", message, testCase.message)
			}
			if message != "" {
				return
			}
			if got.Limit != testCase.want.Limit || got.Keyword != testCase.want.Keyword {
				t.Fatalf("查询不一致：%+v != %+v", got, testCase.want)
			}
			if len(got.SelectedIDs) != len(testCase.want.SelectedIDs) {
				t.Fatalf("selectedIds 不一致：%v != %v", got.SelectedIDs, testCase.want.SelectedIDs)
			}
			for index, id := range testCase.want.SelectedIDs {
				if got.SelectedIDs[index] != id {
					t.Fatalf("selectedIds 不一致：%v", got.SelectedIDs)
				}
			}
		})
	}

	// selectedIds 数量上限 50：超出部分直接截断。
	ids := map[string][]string{"selectedIds": {}}
	values := []string{}
	for index := 0; index < 60; index++ {
		values = append(values, string(rune('a'+index%26))+string(rune('0'+index/26)))
	}
	ids["selectedIds"] = values
	got, message := NormalizeManualTestOptionsQuery(ids)
	if message != "" || len(got.SelectedIDs) != 50 {
		t.Fatalf("selectedIds 上限不一致：%d %q", len(got.SelectedIDs), message)
	}
}

func TestW2RuntimeEndpointModeNormalizers(t *testing.T) {
	context := endpointModeDefaultContext{providerCode: "gpt",
		protocolCode: openAIProtocolCode, protocolVersion: openAIProtocolVersion}

	t.Run("anthropic 过滤未知并回退默认", func(t *testing.T) {
		got := normalizeAnthropicEndpointModesForRuntime([]string{"messages_json", "bogus", "messages_json"}, context)
		if len(got) != 1 || got[0] != "messages_json" {
			t.Fatalf("归一结果不一致：%v", got)
		}
		fallback := normalizeAnthropicEndpointModesForRuntime([]string{"nope"}, context)
		if len(fallback) == 0 || fallback[0] != "messages_json" {
			t.Fatalf("默认回退不一致：%v", fallback)
		}
	})
	t.Run("gemini 过滤未知并回退默认", func(t *testing.T) {
		got := normalizeGeminiEndpointModesForRuntime([]string{"generate_content_sse", "chat_json"}, context)
		if len(got) != 1 || got[0] != "generate_content_sse" {
			t.Fatalf("归一结果不一致：%v", got)
		}
		fallback := normalizeGeminiEndpointModesForRuntime(nil, context)
		if len(fallback) == 0 {
			t.Fatal("默认回退不应为空")
		}
		for _, mode := range fallback {
			if !isGeminiEndpointMode(mode) {
				t.Fatalf("默认值包含非 gemini 模式：%s", mode)
			}
		}
	})
	// hybrid 运行时归一（normalizeHybridEndpointModesForRuntime）已随 §555
	// 终态扫描拆除（B4④）：legacy hybrid token 不再是供应商维度。
}

func TestW2OpenAIModelMappingRuntimeConversion(t *testing.T) {
	openAI := manualTestModeSource{ProviderCode: "gpt", ProtocolCode: openAIProtocolCode, ProtocolVersion: openAIProtocolVersion}
	// legacy hybrid token 无协议面：跨协议转换矩阵已随 §555 终态扫描拆除
	//（B4④），只剩同族直通与 stream→generate 归一。
	hybrid := manualTestModeSource{ProviderCode: "hybrid"}

	cases := []struct {
		name      string
		mapping   ModelMapping
		source    manualTestModeSource
		supported bool
	}{
		{"同族恒等", ModelMapping{SourceEndpointFamily: "chat_completions", UpstreamEndpointFamily: "chat_completions"}, openAI, true},
		{"gemini 流式到非流式", ModelMapping{SourceEndpointFamily: "stream_generate_content", UpstreamEndpointFamily: "generate_content"}, openAI, true},
		{"openai responses 到 chat 退役", ModelMapping{SourceEndpointFamily: "responses", UpstreamEndpointFamily: "chat_completions"}, openAI, false},
		{"openai messages 到 chat 不支持", ModelMapping{SourceEndpointFamily: "messages", UpstreamEndpointFamily: "chat_completions"}, openAI, false},
		{"hybrid 同族直通保留", ModelMapping{SourceEndpointFamily: "chat_completions", UpstreamEndpointFamily: "chat_completions"}, hybrid, true},
		{"hybrid messages 到 chat 退役", ModelMapping{SourceEndpointFamily: "messages", UpstreamEndpointFamily: "chat_completions"}, hybrid, false},
		{"hybrid chat 到 messages 退役", ModelMapping{SourceEndpointFamily: "chat_completions", UpstreamEndpointFamily: "messages"}, hybrid, false},
		{"hybrid responses 到 messages 退役", ModelMapping{SourceEndpointFamily: "responses", UpstreamEndpointFamily: "messages"}, hybrid, false},
		{"hybrid generate_content 到 chat 退役", ModelMapping{SourceEndpointFamily: "generate_content", UpstreamEndpointFamily: "chat_completions"}, hybrid, false},
		{"hybrid stream 到 messages 退役", ModelMapping{SourceEndpointFamily: "stream_generate_content", UpstreamEndpointFamily: "messages"}, hybrid, false},
		{"hybrid chat 到 generate_content 退役", ModelMapping{SourceEndpointFamily: "chat_completions", UpstreamEndpointFamily: "generate_content"}, hybrid, false},
		{"hybrid responses 到 generate_content 退役", ModelMapping{SourceEndpointFamily: "responses", UpstreamEndpointFamily: "generate_content"}, hybrid, false},
		{"hybrid messages 到 generate_content 退役", ModelMapping{SourceEndpointFamily: "messages", UpstreamEndpointFamily: "generate_content"}, hybrid, false},
		{"hybrid chat 到 chat 变体不支持", ModelMapping{SourceEndpointFamily: "chat_completions", UpstreamEndpointFamily: "responses"}, hybrid, false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := isOpenAIModelMappingRuntimeConversionSupported(testCase.mapping, testCase.source)
			if got != testCase.supported {
				t.Fatalf("转换支持判定不一致：%v", got)
			}
		})
	}
}

func TestW2ResolveTestAccountModelMapping(t *testing.T) {
	source := manualTestModeSource{
		ProviderCode: "gpt", ProtocolCode: openAIProtocolCode, ProtocolVersion: openAIProtocolVersion,
		SupportedModels: []string{"anchor"},
		ModelMappings: []ModelMapping{
			{SourceModel: "m1", SourceEndpointFamily: "chat_completions", UpstreamModel: "u1", UpstreamEndpointFamily: "chat_completions", Enabled: boolPtr(true)},
			{SourceModel: "m2", SourceEndpointFamily: "chat_completions", UpstreamModel: "u2", UpstreamEndpointFamily: "responses", Enabled: boolPtr(false)},
			{SourceModel: "m3", SourceEndpointFamily: "chat_completions", UpstreamModel: "m3", UpstreamEndpointFamily: "chat_completions"},
			{SourceModel: "m4", SourceEndpointFamily: "chat_completions", UpstreamModel: "u4", UpstreamEndpointFamily: "messages"},
			// 已退役组合：responses→chat_completions 行存在也不再解析。
			{SourceModel: "m5", SourceEndpointFamily: "responses", UpstreamModel: "u5", UpstreamEndpointFamily: "chat_completions", Enabled: boolPtr(true)},
			{SourceModel: "m6", SourceEndpointFamily: "messages", UpstreamModel: "u6", UpstreamEndpointFamily: "messages", Enabled: boolPtr(true)},
			{SourceModel: "prefix-*", SourceMatchMode: "prefix", SourceEndpointFamily: "chat_completions", UpstreamModel: "target-*", UpstreamEndpointFamily: "chat_completions"},
			{SourceModel: "fixed-*", SourceMatchMode: "prefix", SourceEndpointFamily: "chat_completions", UpstreamModel: "fixed-target", UpstreamEndpointFamily: "chat_completions"},
			// 读库目标模式优先于名字推导；非法模式行跳过。
			{SourceModel: "db-mode", SourceEndpointFamily: "chat_completions", UpstreamModel: "db-exact", TargetMatchMode: "exact", UpstreamEndpointFamily: "chat_completions"},
			{SourceModel: "bad-source-mode", SourceMatchMode: "sideways", SourceEndpointFamily: "chat_completions", UpstreamModel: "bad-source", UpstreamEndpointFamily: "chat_completions"},
			{SourceModel: "bad-target-mode", SourceEndpointFamily: "chat_completions", UpstreamModel: "bad-target", TargetMatchMode: "sideways", UpstreamEndpointFamily: "chat_completions"},
		},
	}
	if got := resolveTestAccountModelMapping(source, "", "chat_completions"); got != nil {
		t.Fatalf("空模型应返回 nil：%v", got)
	}
	if got := resolveTestAccountModelMapping(source, "m1", ""); got != nil {
		t.Fatalf("空 family 应返回 nil：%v", got)
	}
	if got := resolveTestAccountModelMapping(source, "m1", "unknown_family"); got != nil {
		t.Fatalf("不支持 family 应返回 nil：%v", got)
	}
	if got := resolveTestAccountModelMapping(source, "missing", "chat_completions"); got != nil {
		t.Fatalf("无映射应返回 nil：%v", got)
	}
	if got := resolveTestAccountModelMapping(source, "m2", "chat_completions"); got != nil {
		t.Fatalf("禁用映射应返回 nil：%v", got)
	}
	if got := resolveTestAccountModelMapping(source, "m3", "chat_completions"); got != nil {
		t.Fatalf("恒等映射应返回 nil：%v", got)
	}
	if got := resolveTestAccountModelMapping(source, "m4", "chat_completions"); got != nil {
		t.Fatalf("不支持的转换应返回 nil：%v", got)
	}
	if got := resolveTestAccountModelMapping(source, "m5", "responses"); got != nil {
		t.Fatalf("已退役 responses→chat 映射应返回 nil：%v", got)
	}
	resolved := resolveTestAccountModelMapping(source, "m1", "chat_completions")
	if resolved == nil || resolved.UpstreamModel != "u1" || resolved.UpstreamEndpointFamily != "chat_completions" {
		t.Fatalf("正常解析不一致：%v", resolved)
	}
	prefixResolved := resolveTestAccountModelMapping(source, "prefix-video", "chat_completions")
	if prefixResolved == nil || prefixResolved.UpstreamModel != "target-video" ||
		prefixResolved.TargetMatchMode != "prefix" {
		t.Fatalf("prefix 源/目标后缀替换不一致：%v", prefixResolved)
	}
	fixedResolved := resolveTestAccountModelMapping(source, "fixed-video", "chat_completions")
	if fixedResolved == nil || fixedResolved.UpstreamModel != "fixed-target" ||
		fixedResolved.TargetMatchMode != "exact" {
		t.Fatalf("prefix 源→exact 目标不一致：%v", fixedResolved)
	}
	if got := resolveTestAccountModelMapping(source, "bad-source-mode", "chat_completions"); got != nil {
		t.Fatalf("词表外源模式应跳过：%v", got)
	}
	if got := resolveTestAccountModelMapping(source, "bad-target-mode", "chat_completions"); got != nil {
		t.Fatalf("词表外目标模式应跳过：%v", got)
	}
	dbModeResolved := resolveTestAccountModelMapping(source, "db-mode", "chat_completions")
	if dbModeResolved == nil || dbModeResolved.UpstreamModel != "db-exact" ||
		dbModeResolved.TargetMatchMode != "exact" {
		t.Fatalf("读库目标模式应优先：%v", dbModeResolved)
	}
	// 无 exact 锚点的异常账户不参与映射（与网关 Resolve 同口径）。
	noAnchor := source
	noAnchor.SupportedModels = nil
	if got := resolveTestAccountModelMapping(noAnchor, "m1", "chat_completions"); got != nil {
		t.Fatalf("无 exact 锚点不得解析映射：%v", got)
	}
	// gemini 的 openai chat 档案不支持 messages 源。
	geminiChat := manualTestModeSource{ProviderCode: geminiProviderCode,
		ProviderProtocolProfileID: geminiOpenAIChatV1BetaProfile,
		ModelMappings:             source.ModelMappings}
	if got := resolveTestAccountModelMapping(geminiChat, "m6", "messages"); got != nil {
		t.Fatalf("gemini chat 档案 messages 源应返回 nil：%v", got)
	}
	// openai 档案下 messages 同族可解析（证明上面的 nil 来自档案门而非矩阵）。
	if got := resolveTestAccountModelMapping(source, "m6", "messages"); got == nil || got.UpstreamModel != "u6" {
		t.Fatalf("openai 档案 messages 同族应解析：%v", got)
	}
}

func TestW2IsAccountManualTestModel(t *testing.T) {
	openAI := manualTestModeSource{ProviderCode: "gpt", ProtocolCode: openAIProtocolCode, ProtocolVersion: openAIProtocolVersion}
	anthropic := manualTestModeSource{ProviderCode: anthropicProviderCode, ProtocolCode: anthropicProtocolCodeConstant, ProtocolVersion: anthropicProtocolVersionConstant}
	gemini := manualTestModeSource{ProviderCode: geminiProviderCode, ProtocolCode: geminiProtocolCodeConstant, ProtocolVersion: geminiProtocolVersionConstant}
	// legacy hybrid token 无协议面：与未知供应商同类（B4④ 残留门拆除）。
	hybrid := manualTestModeSource{ProviderCode: "hybrid"}

	t.Run("audio 模式一律不可测", func(t *testing.T) {
		if isAccountManualTestModel(testCatalogItem{Mode: "Audio"}, openAI) {
			t.Fatal("audio 模式应不可测")
		}
	})
	t.Run("有启用映射即通过", func(t *testing.T) {
		source := manualTestModeSource{ModelMappings: []ModelMapping{{SourceModel: "m1", Enabled: boolPtr(true)}}}
		if !isAccountManualTestModel(testCatalogItem{Model: "m1", Mode: "image_generation"}, source) {
			t.Fatal("映射命中的模型应可测")
		}
		disabled := manualTestModeSource{ModelMappings: []ModelMapping{{SourceModel: "m1", Enabled: boolPtr(false)}}}
		if isAccountManualTestModel(testCatalogItem{Model: "m1", Mode: "image_generation"}, disabled) {
			t.Fatal("禁用映射不应命中")
		}
		invalidMode := manualTestModeSource{ModelMappings: []ModelMapping{{SourceModel: "m1", SourceMatchMode: "sideways", Enabled: boolPtr(true)}}}
		if isAccountManualTestModel(testCatalogItem{Model: "m1", Mode: "image_generation"}, invalidMode) {
			t.Fatal("词表外映射模式不应命中")
		}
	})
	t.Run("空协议列表按模式排除图像", func(t *testing.T) {
		if !isAccountManualTestModel(testCatalogItem{Mode: "chat"}, openAI) {
			t.Fatal("空协议列表的文本模型应可测")
		}
		if isAccountManualTestModel(testCatalogItem{Mode: "image_generation"}, openAI) {
			t.Fatal("图像生成模式应排除")
		}
		if isAccountManualTestModel(testCatalogItem{Mode: "image"}, openAI) {
			t.Fatal("图像模式应排除")
		}
	})
	t.Run("hybrid 协议判定（终态：未注册上下文一律不可测）", func(t *testing.T) {
		if isAccountManualTestModel(testCatalogItem{SupportedAPIProtocols: []string{"chat_completions"}}, hybrid) {
			t.Fatal("hybrid token 未注册上下文不得放行文本协议")
		}
		if isAccountManualTestModel(testCatalogItem{SupportedAPIProtocols: []string{"stream_generate_content"}}, hybrid) {
			t.Fatal("hybrid token 未注册上下文不得放行流式协议")
		}
		if isAccountManualTestModel(testCatalogItem{SupportedAPIProtocols: []string{"images"}}, manualTestModeSource{ProviderCode: "hybrid"}) {
			t.Fatal("hybrid token api_key 不得放行 images")
		}
		if isAccountManualTestModel(testCatalogItem{SupportedAPIProtocols: []string{"embeddings"}}, hybrid) {
			t.Fatal("hybrid token 不得放行 embeddings")
		}
	})
	t.Run("openai 协议判定", func(t *testing.T) {
		if !isAccountManualTestModel(testCatalogItem{SupportedAPIProtocols: []string{"responses"}}, openAI) {
			t.Fatal("openai 支持 responses")
		}
		if !isAccountManualTestModel(testCatalogItem{SupportedAPIProtocols: []string{"images"}}, manualTestModeSource{ProviderCode: "gpt", ProtocolCode: openAIProtocolCode, ProtocolVersion: openAIProtocolVersion}) {
			t.Fatal("openai api_key 支持 images")
		}
		if isAccountManualTestModel(testCatalogItem{SupportedAPIProtocols: []string{"messages"}}, openAI) {
			t.Fatal("openai 不支持 messages")
		}
	})
	t.Run("anthropic 与 gemini 协议判定", func(t *testing.T) {
		if !isAccountManualTestModel(testCatalogItem{SupportedAPIProtocols: []string{"messages"}}, anthropic) {
			t.Fatal("anthropic 支持 messages")
		}
		if isAccountManualTestModel(testCatalogItem{SupportedAPIProtocols: []string{"chat_completions"}}, anthropic) {
			t.Fatal("anthropic 不支持 chat_completions")
		}
		if !isAccountManualTestModel(testCatalogItem{SupportedAPIProtocols: []string{"generate_content"}}, gemini) {
			t.Fatal("gemini 支持 generate_content")
		}
		if !isAccountManualTestModel(testCatalogItem{SupportedAPIProtocols: []string{"interactions"}}, gemini) {
			t.Fatal("gemini 支持 interactions")
		}
		if isAccountManualTestModel(testCatalogItem{SupportedAPIProtocols: []string{"responses"}}, gemini) {
			t.Fatal("gemini 不支持 responses")
		}
	})
}

func TestW2EndpointModeProtocolFamily(t *testing.T) {
	if _, err := endpointModeProtocolFamily("images_json"); err == nil {
		t.Fatal("images_json 应返回错误")
	}
	families := map[string]string{
		"chat_json": "chat_completions", "chat_sse": "chat_completions",
		"responses_json": "responses", "responses_sse": "responses",
		"messages_json": "messages", "messages_sse": "messages",
		"generate_content_sse":  "stream_generate_content",
		"generate_content_json": "generate_content", "count_tokens": "generate_content",
	}
	for mode, family := range families {
		got, err := endpointModeProtocolFamily(mode)
		if err != nil || got != family {
			t.Fatalf("family 不一致：%s -> %q %v", mode, got, err)
		}
	}
}

func TestW2OptionMergeHelpers(t *testing.T) {
	t.Run("发布日期归一", func(t *testing.T) {
		cases := map[string]string{
			"2026-01-02":            "2026-01-02",
			" 2026-01-02T10:00:00Z": "2026-01-02",
			"20260102":              "",
			"2026-1-2":              "",
			"2026-13-01":            "",
			"2026-00-10":            "",
			"2026-01-32":            "",
			"":                      "",
		}
		for input, want := range cases {
			if got := normalizedOptionReleaseDate(input); got != want {
				t.Fatalf("日期归一不一致：%q -> %q (期望 %q)", input, got, want)
			}
		}
	})
	t.Run("scope 优先级", func(t *testing.T) {
		if optionScopePriorityValue(catalogScopeGlobal) != 2 ||
			optionScopePriorityValue("built_in") != 1 || optionScopePriorityValue("") != 1 {
			t.Fatal("scope 优先级不一致")
		}
		if testCatalogScopePriority(catalogScopeGlobal) != 2 ||
			testCatalogScopePriority(catalogScopeBuiltIn) != 1 {
			t.Fatal("目录 scope 优先级不一致")
		}
	})
	t.Run("字符串去重", func(t *testing.T) {
		if got := dedupeTestStrings([]string{"a", "b", "a"}); len(got) != 2 || got[0] != "a" || got[1] != "b" {
			t.Fatalf("去重结果不一致：%v", got)
		}
	})
	t.Run("目录日期比较", func(t *testing.T) {
		if testCatalogReleaseDate("2026-01-02T00:00:00Z") != "2026-01-02" || testCatalogReleaseDate("short") != "" {
			t.Fatal("目录日期归一不一致")
		}
	})
	t.Run("启用映射检测", func(t *testing.T) {
		mappings := []ModelMapping{{SourceModel: "m1", Enabled: boolPtr(false)}, {SourceModel: "m2"}}
		if hasEnabledTestModelMapping(mappings, "m1") {
			t.Fatal("禁用映射不应命中")
		}
		if !hasEnabledTestModelMapping(mappings, "m2") {
			t.Fatal("默认启用映射应命中")
		}
	})
}

func TestW2AccountTestEndpointModeOrder(t *testing.T) {
	anthropic := manualTestModeSource{ProviderCode: anthropicProviderCode, ProtocolCode: anthropicProtocolCodeConstant,
		ProtocolVersion: anthropicProtocolVersionConstant, HealthCheckEndpointMode: "messages_sse"}
	got := accountTestEndpointModeOrder(anthropic)
	if len(got) != 2 || got[0] != "messages_sse" || got[1] != "messages_json" {
		t.Fatalf("anthropic 顺序不一致：%v", got)
	}
	gemini := manualTestModeSource{ProviderCode: geminiProviderCode, ProtocolCode: geminiProtocolCodeConstant,
		ProtocolVersion: geminiProtocolVersionConstant}
	got = accountTestEndpointModeOrder(gemini)
	if len(got) == 0 || got[0] != "interactions_sse" {
		t.Fatalf("gemini 顺序不一致（流式优先）：%v", got)
	}
	// legacy hybrid token：hybrid 顺序分支已随 §555 终态扫描拆除（B4④），
	// 无协议面时按默认协议族顺序（oauth 之外的四值 openai 族列表）。
	hybrid := manualTestModeSource{ProviderCode: "hybrid", HealthCheckEndpointMode: "chat_json"}
	got = accountTestEndpointModeOrder(hybrid)
	if len(got) != 4 || got[0] != "chat_json" || got[1] != "chat_sse" {
		t.Fatalf("hybrid token 应按默认协议族顺序（defaultMode 置顶）：%v", got)
	}
	apiKey := manualTestModeSource{ProviderCode: "gpt", HealthCheckEndpointMode: "chat_sse"}
	got = accountTestEndpointModeOrder(apiKey)
	if len(got) != 4 || got[0] != "chat_sse" || got[3] != "responses_json" {
		t.Fatalf("api_key 顺序不一致：%v", got)
	}
}

func TestW2AccountManualTestEndpointModesFilters(t *testing.T) {
	// anthropic 源只保留 anthropic 模式，且顺序按 mode order 收敛。
	source := manualTestModeSource{
		ProviderCode: anthropicProviderCode, ProtocolCode: anthropicProtocolCodeConstant, ProtocolVersion: anthropicProtocolVersionConstant,
		SupportedEndpointModes:  []string{"messages_json", "chat_json", "messages_sse"},
		HealthCheckEndpointMode: "messages_sse",
	}
	got := accountManualTestEndpointModes(source)
	if len(got) != 2 || got[0] != "messages_sse" || got[1] != "messages_json" {
		t.Fatalf("anthropic 模式过滤不一致：%v", got)
	}
	// 未知协议族回落为空。
	unknown := manualTestModeSource{ProviderCode: "custom", ProtocolCode: "grpc", ProtocolVersion: "v9"}
	if got := accountManualTestEndpointModes(unknown); len(got) != 0 {
		t.Fatalf("未知协议族应为空：%v", got)
	}
}

func TestW2AccountTestUnavailableMessage(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	blocker := func(scope, status, reason, label string) EffectiveAvailability {
		availability := EffectiveAvailability{Available: false, Status: status, Label: label}
		if scope != "" {
			availability.BlockerScope = &scope
		}
		if reason != "" {
			availability.Reason = &reason
		}
		return availability
	}
	ownerItem := ListItem{AccessType: "owner"}
	if message := accountTestUnavailableMessage(ownerItem, now); message != "" {
		t.Fatalf("owner 账户始终可测：%q", message)
	}
	authorizedAvailable := ListItem{AccessType: "authorized",
		EffectiveAvailability: EffectiveAvailability{Available: true}}
	if message := accountTestUnavailableMessage(authorizedAvailable, now); message != "" {
		t.Fatalf("可用授权实例应可测：%q", message)
	}
	runtimeBlocker := ListItem{AccessType: "authorized", EffectiveAvailability: blocker("runtime", "cooldown", "冷却", "冷却中")}
	if message := accountTestUnavailableMessage(runtimeBlocker, now); message != "" {
		t.Fatalf("runtime blocker 应放行：%q", message)
	}
	instanceDisabled := ListItem{AccessType: "authorized", EffectiveAvailability: blocker("authorized_instance", "instance_disabled", "", "")}
	if message := accountTestUnavailableMessage(instanceDisabled, now); message != "" {
		t.Fatalf("instance_disabled 应放行：%q", message)
	}
	// 可恢复失败态：active + 未过期 + 绑定分组 → 放行；其余拒绝并带原因。
	groupID := "grp-1"
	recoverable := ListItem{AccessType: "authorized", BoundGroupID: &groupID, Status: "pending_test",
		EffectiveAvailability: blocker("authorized_instance", "instance_pending_test", "等待健康检查", "待检查")}
	if message := accountTestUnavailableMessage(recoverable, now); message != "" {
		t.Fatalf("可恢复失败态应放行：%q", message)
	}
	expired := "2020-01-01T00:00:00Z"
	expiredItem := ListItem{AccessType: "authorized", BoundGroupID: &groupID, Status: "pending_test", AccountExpiresAt: &expired,
		EffectiveAvailability: blocker("authorized_instance", "instance_pending_test", "等待健康检查", "待检查")}
	if message := accountTestUnavailableMessage(expiredItem, now); message != "等待健康检查" {
		t.Fatalf("过期实例应拒绝并带原因：%q", message)
	}
	activeBlocked := ListItem{AccessType: "authorized", BoundGroupID: &groupID, Status: "active",
		EffectiveAvailability: blocker("authorized_instance", "instance_error", "实例错误", "错误")}
	if message := accountTestUnavailableMessage(activeBlocked, now); message != "实例错误" {
		t.Fatalf("active 实例应拒绝：%q", message)
	}
	// 未绑定分组时不可恢复。
	unbound := ListItem{AccessType: "authorized", Status: "pending_test",
		EffectiveAvailability: blocker("authorized_instance", "instance_pending_test", "等待健康检查", "待检查")}
	if message := accountTestUnavailableMessage(unbound, now); message != "等待健康检查" {
		t.Fatalf("未绑定分组应拒绝：%q", message)
	}
	// 无原因时回退 label。
	labeled := ListItem{AccessType: "authorized",
		EffectiveAvailability: blocker("", "", "", "维护中")}
	if message := accountTestUnavailableMessage(labeled, now); message != "维护中" {
		t.Fatalf("label 回退不一致：%q", message)
	}
}

func TestW2TestCatalogSourceCodes(t *testing.T) {
	env := newTestFamilyEnv(t, nil)
	env.login(t, "root", "root-pass", "super_admin")
	// gpt 供应商（openai/v1 档案）是 openai 协议族的既有成员。
	env.seedTestCatalog(t)
	store := env.store
	ctx := ensureCtx(context.Background())

	// B4 ⑧：目录源码与 providers.modelCatalogSourceProviderCodes 同构单值归一
	// （设计 §3：vendor_code 即目录归属维度，源扩展随 providers/profiles 退役
	// 拆除）。旧 providers/profiles 聚合 fixture 不再被目录链消费，不补插。
	t.Run("普通供应商直通", func(t *testing.T) {
		codes, err := store.testCatalogSourceCodes(ctx, "gpt")
		if err != nil || len(codes) != 1 || codes[0] != "gpt" {
			t.Fatalf("gpt 源码不一致：%v %v", codes, err)
		}
	})
	t.Run("空供应商返回空", func(t *testing.T) {
		codes, err := store.testCatalogSourceCodes(ctx, "  ")
		if err != nil || len(codes) != 0 {
			t.Fatalf("空供应商应返回空：%v %v", codes, err)
		}
	})
	t.Run("hybrid 归一单值（目录查询恒空）", func(t *testing.T) {
		// hybrid 不在 vendors 值域（设计 §439），源码恒为单值、models 目录行
		// 自然为空；旧三族目录池聚合随协议子供应商源扩展拆除（§555：运行时
		// providerCode=hybrid 引用终态清零）。
		codes, err := store.testCatalogSourceCodes(ctx, "hybrid")
		if err != nil || len(codes) != 1 || codes[0] != "hybrid" {
			t.Fatalf("hybrid 源码应单值归一：%v %v", codes, err)
		}
	})
	t.Run("openai 兼容归一单值", func(t *testing.T) {
		codes, err := store.testCatalogSourceCodes(ctx, "openai")
		if err != nil || len(codes) != 1 || codes[0] != "openai" {
			t.Fatalf("openai 兼容源码应单值归一：%v %v", codes, err)
		}
	})
}

func TestW2StoreHelpersEdge(t *testing.T) {
	t.Run("scopedOwnerID 空 access", func(t *testing.T) {
		if scopedOwnerID(nil) != "" {
			t.Fatal("nil access 应返回空")
		}
	})
	t.Run("credentialTextPresent", func(t *testing.T) {
		if credentialTextPresent(" x ") != true || credentialTextPresent("   ") != false ||
			credentialTextPresent(42) != false || credentialTextPresent(nil) != false {
			t.Fatal("credentialTextPresent 判定不一致")
		}
	})
	t.Run("scheduleToMap 与 JSON 串", func(t *testing.T) {
		if scheduleToMap(nil) != nil {
			t.Fatal("nil schedule 应返回 nil map")
		}
		if scheduleToJSONString("not-a-schedule") != nil {
			t.Fatal("非 schedule 类型应返回 nil")
		}
		schedule := &AvailabilitySchedule{Enabled: true}
		if scheduleToJSONString(schedule) == nil {
			t.Fatal("schedule 应能序列化")
		}
	})
	t.Run("normalizeDraftTextList 去重去空白", func(t *testing.T) {
		got := normalizeDraftTextList([]string{" a ", "a", "", "b"})
		if len(got) != 2 || got[0] != "a" || got[1] != "b" {
			t.Fatalf("归一结果不一致：%v", got)
		}
	})
}
