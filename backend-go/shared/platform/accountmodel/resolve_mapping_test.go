package accountmodel

import "testing"

// TestResolveMappingRules 锁定映射侧解析（探针/人工测试复用入口）：exact 优先、
// prefix 最长与后缀替换、歧义拒绝、family/模式/恒等/出站名门禁。支持项竞争
// 由 Resolve 的测试覆盖，本函数刻意不参与。
func TestResolveMappingRules(t *testing.T) {
	row := func(source, sourceMode, sourceFamily, target, targetMode, targetFamily string, enabled bool) Mapping {
		return Mapping{
			SourceModel:          source,
			SourceMatchMode:      sourceMode,
			SourceEndpointFamily: sourceFamily,
			TargetModel:          target,
			TargetMatchMode:      targetMode,
			TargetEndpointFamily: targetFamily,
			Enabled:              enabled,
		}
	}
	cases := []struct {
		name       string
		model      string
		family     string
		mappings   []Mapping
		wantOK     bool
		wantModel  string
		wantFamily string
		wantSource string
		wantTarget string
	}{
		{
			name: "exact源改写exact目标", model: "alias", family: FamilyChatCompletions,
			mappings:   []Mapping{row("alias", MatchModeExact, FamilyChatCompletions, "upstream-model", MatchModeExact, FamilyChatCompletions, true)},
			wantOK:     true,
			wantModel:  "upstream-model",
			wantFamily: FamilyChatCompletions,
			wantSource: MatchModeExact,
			wantTarget: MatchModeExact,
		},
		{
			name: "prefix源后缀替换prefix目标", model: "company-video", family: FamilyChatCompletions,
			mappings:   []Mapping{row("company-*", MatchModePrefix, FamilyChatCompletions, "wan3.0-*", MatchModePrefix, FamilyChatCompletions, true)},
			wantOK:     true,
			wantModel:  "wan3.0-video",
			wantFamily: FamilyChatCompletions,
			wantSource: MatchModePrefix,
			wantTarget: MatchModePrefix,
		},
		{
			name: "prefix源改写exact目标", model: "alias-fast", family: FamilyChatCompletions,
			mappings:   []Mapping{row("alias-*", MatchModePrefix, FamilyChatCompletions, "upstream-fast", MatchModeExact, FamilyChatCompletions, true)},
			wantOK:     true,
			wantModel:  "upstream-fast",
			wantFamily: FamilyChatCompletions,
			wantSource: MatchModePrefix,
			wantTarget: MatchModeExact,
		},
		{
			name: "exact优先于prefix", model: "gpt-4.1", family: FamilyChatCompletions,
			mappings: []Mapping{
				row("gpt-*", MatchModePrefix, FamilyChatCompletions, "prefix-*", MatchModePrefix, FamilyChatCompletions, true),
				row("gpt-4.1", MatchModeExact, FamilyChatCompletions, "exact-target", MatchModeExact, FamilyChatCompletions, true),
			},
			wantOK:     true,
			wantModel:  "exact-target",
			wantFamily: FamilyChatCompletions,
			wantSource: MatchModeExact,
			wantTarget: MatchModeExact,
		},
		{
			name: "最长前缀优先", model: "a-b-c", family: FamilyChatCompletions,
			mappings: []Mapping{
				row("a-*", MatchModePrefix, FamilyChatCompletions, "short-*", MatchModePrefix, FamilyChatCompletions, true),
				row("a-b-*", MatchModePrefix, FamilyChatCompletions, "long-*", MatchModePrefix, FamilyChatCompletions, true),
			},
			wantOK:     true,
			wantModel:  "long-c",
			wantFamily: FamilyChatCompletions,
			wantSource: MatchModePrefix,
			wantTarget: MatchModePrefix,
		},
		{
			name: "同长度前缀歧义拒绝", model: "ab-x", family: FamilyChatCompletions,
			mappings: []Mapping{
				row("ab-*", MatchModePrefix, FamilyChatCompletions, "one-*", MatchModePrefix, FamilyChatCompletions, true),
				row("ab-*", MatchModePrefix, FamilyChatCompletions, "two-*", MatchModePrefix, FamilyChatCompletions, true),
			},
		},
		{
			name: "停用行跳过", model: "alias", family: FamilyChatCompletions,
			mappings: []Mapping{row("alias", MatchModeExact, FamilyChatCompletions, "target", MatchModeExact, FamilyChatCompletions, false)},
		},
		{
			name: "跨族不命中", model: "alias", family: FamilyChatCompletions,
			mappings: []Mapping{row("alias", MatchModeExact, FamilyChatCompletions, "target", MatchModeExact, FamilyResponses, true)},
		},
		{
			name: "不可映射源族跳过", model: "alias", family: "interactions",
			mappings: []Mapping{row("alias", MatchModeExact, "interactions", "target", MatchModeExact, "interactions", true)},
		},
		{
			name: "Gemini流式归一目标族", model: "gemini-alias", family: FamilyStreamGenerateContent,
			mappings:   []Mapping{row("gemini-alias", MatchModeExact, FamilyStreamGenerateContent, "gemini-target", MatchModeExact, FamilyGenerateContent, true)},
			wantOK:     true,
			wantModel:  "gemini-target",
			wantFamily: FamilyGenerateContent,
			wantSource: MatchModeExact,
			wantTarget: MatchModeExact,
		},
		{
			name: "媒体域同族映射", model: "img-alias", family: FamilyImages,
			mappings:   []Mapping{row("img-alias", MatchModeExact, FamilyImages, "img-target", MatchModeExact, FamilyImages, true)},
			wantOK:     true,
			wantModel:  "img-target",
			wantFamily: FamilyImages,
			wantSource: MatchModeExact,
			wantTarget: MatchModeExact,
		},
		{
			name: "精确源到通配目标拒绝", model: "alias", family: FamilyChatCompletions,
			mappings: []Mapping{row("alias", MatchModeExact, FamilyChatCompletions, "target-*", MatchModePrefix, FamilyChatCompletions, true)},
		},
		{
			name: "左右恒等拒绝", model: "alias", family: FamilyChatCompletions,
			mappings: []Mapping{row("alias", MatchModeExact, FamilyChatCompletions, "alias", MatchModeExact, FamilyChatCompletions, true)},
		},
		{
			name: "非法出站名拒绝", model: "alias", family: FamilyChatCompletions,
			mappings: []Mapping{row("alias", MatchModeExact, FamilyChatCompletions, "bad model", MatchModeExact, FamilyChatCompletions, true)},
		},
		{
			name: "空请求名不命中", model: " ", family: FamilyChatCompletions,
			mappings: []Mapping{row("alias", MatchModeExact, FamilyChatCompletions, "target", MatchModeExact, FamilyChatCompletions, true)},
		},
		{
			name: "空族不命中", model: "alias", family: "",
			mappings: []Mapping{row("alias", MatchModeExact, FamilyChatCompletions, "target", MatchModeExact, FamilyChatCompletions, true)},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			resolution, ok := ResolveMapping(testCase.model, testCase.family, []string{"anchor"}, testCase.mappings)
			if ok != testCase.wantOK {
				t.Fatalf("命中=%v，期望 %v：%+v", ok, testCase.wantOK, resolution)
			}
			if !ok {
				return
			}
			if resolution.OutboundModel != testCase.wantModel ||
				resolution.TargetEndpointFamily != testCase.wantFamily ||
				resolution.SourceMatchMode != testCase.wantSource ||
				resolution.TargetMatchMode != testCase.wantTarget ||
				resolution.MatchKind != MatchKindMapping {
				t.Fatalf("解析结果=%+v，期望 model=%q family=%q source=%q target=%q",
					resolution, testCase.wantModel, testCase.wantFamily, testCase.wantSource, testCase.wantTarget)
			}
		})
	}
}

func TestResolveMappingRequiresExactAnchor(t *testing.T) {
	rows := []Mapping{{
		SourceModel: "alias", SourceMatchMode: MatchModeExact,
		SourceEndpointFamily: FamilyChatCompletions,
		TargetModel:          "target", TargetMatchMode: MatchModeExact,
		TargetEndpointFamily: FamilyChatCompletions, Enabled: true,
	}}
	if _, ok := ResolveMapping("alias", FamilyChatCompletions, nil, rows); ok {
		t.Fatal("无 exact 锚点的账户不得解析映射")
	}
	if _, ok := ResolveMapping("alias", FamilyChatCompletions, []string{}, rows); ok {
		t.Fatal("空 exact 锚点集合不得解析映射")
	}
}

// TestResolveAmbiguousShorterPrefixDoesNotMaskLongerSupport 锁定同长前缀歧义
// 只在它确实是最长命中时拒绝：较短的重复映射行不得遮蔽更长的 prefix 支持项。
func TestResolveAmbiguousShorterPrefixDoesNotMaskLongerSupport(t *testing.T) {
	rows := []Mapping{
		{SourceModel: "company-*", SourceMatchMode: MatchModePrefix, SourceEndpointFamily: FamilyVideoGeneration,
			TargetModel: "one-*", TargetMatchMode: MatchModePrefix, TargetEndpointFamily: FamilyVideoGeneration, Enabled: true},
		{SourceModel: "company-*", SourceMatchMode: MatchModePrefix, SourceEndpointFamily: FamilyVideoGeneration,
			TargetModel: "two-*", TargetMatchMode: MatchModePrefix, TargetEndpointFamily: FamilyVideoGeneration, Enabled: true},
	}
	resolution, ok := Resolve("company-abc-video", FamilyVideoGeneration, []string{"anchor"}, []string{"company-abc-*"}, rows)
	if !ok || resolution.MatchKind != MatchKindDirect || resolution.OutboundModel != "company-abc-video" {
		t.Fatalf("更长的 prefix 支持项应胜出：%+v ok=%v", resolution, ok)
	}
	if _, ok := ResolveMapping("company-abc-video", FamilyVideoGeneration, []string{"anchor"}, rows); ok {
		t.Fatal("仅映射侧解析时同长前缀歧义必须拒绝")
	}
}
