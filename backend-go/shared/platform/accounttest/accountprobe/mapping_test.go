package accountprobe

import "testing"

// TestResolveModelMapping 锁定探针与网关 accountmodel.Resolve 的映射分支同口径
// （自定义模型与模型映射设计 §6.2/§6.3/§6.4）。网关侧一致性由
// accountmodel 包的解析器矩阵测试交叉锁定。
func TestResolveModelMapping(t *testing.T) {
	exact := func(source, family, target, targetFamily string) ModelMapping {
		return ModelMapping{SourceModel: source, SourceEndpointFamily: family,
			UpstreamModel: target, UpstreamEndpointFamily: targetFamily}
	}
	prefix := func(source, family, target, targetFamily string) ModelMapping {
		return ModelMapping{SourceModel: source, SourceMatchMode: MappingMatchModePrefix,
			SourceEndpointFamily: family, UpstreamModel: target,
			UpstreamEndpointFamily: targetFamily, TargetMatchMode: MappingMatchModePrefix}
	}
	cases := []struct {
		name       string
		model      string
		family     string
		anchors    []string
		mappings   []ModelMapping
		wantOK     bool
		wantModel  string
		wantFamily string
		wantSource string
		wantTarget string
	}{
		{
			name: "exact源改写exact目标", model: "alias", family: "chat_completions",
			mappings:   []ModelMapping{exact("alias", "chat_completions", "upstream-model", "chat_completions")},
			wantOK:     true,
			wantModel:  "upstream-model",
			wantFamily: "chat_completions",
			wantSource: MappingMatchModeExact,
			wantTarget: MappingMatchModeExact,
		},
		{
			name: "prefix源改写exact目标", model: "alias-fast", family: "chat_completions",
			mappings:   []ModelMapping{{SourceModel: "alias-*", SourceMatchMode: MappingMatchModePrefix, SourceEndpointFamily: "chat_completions", UpstreamModel: "upstream-fast", UpstreamEndpointFamily: "chat_completions", TargetMatchMode: MappingMatchModeExact}},
			wantOK:     true,
			wantModel:  "upstream-fast",
			wantFamily: "chat_completions",
			wantSource: MappingMatchModePrefix,
			wantTarget: MappingMatchModeExact,
		},
		{
			name: "prefix源后缀替换到prefix目标", model: "company-video", family: "chat_completions",
			mappings:   []ModelMapping{prefix("company-*", "chat_completions", "wan3.0-*", "chat_completions")},
			wantOK:     true,
			wantModel:  "wan3.0-video",
			wantFamily: "chat_completions",
			wantSource: MappingMatchModePrefix,
			wantTarget: MappingMatchModePrefix,
		},
		{
			name: "最长前缀优先", model: "a-b-c", family: "chat_completions",
			mappings: []ModelMapping{
				prefix("a-*", "chat_completions", "short-*", "chat_completions"),
				prefix("a-b-*", "chat_completions", "long-*", "chat_completions"),
			},
			wantOK:     true,
			wantModel:  "long-c",
			wantFamily: "chat_completions",
			wantSource: MappingMatchModePrefix,
			wantTarget: MappingMatchModePrefix,
		},
		{
			name: "exact源优先于prefix源", model: "gpt-4.1", family: "chat_completions",
			mappings: []ModelMapping{
				prefix("gpt-*", "chat_completions", "prefix-*", "chat_completions"),
				exact("gpt-4.1", "chat_completions", "exact-target", "chat_completions"),
			},
			wantOK:     true,
			wantModel:  "exact-target",
			wantFamily: "chat_completions",
			wantSource: MappingMatchModeExact,
			wantTarget: MappingMatchModeExact,
		},
		{
			name: "Gemini stream归一目标族", model: "gemini-alias", family: "stream_generate_content",
			mappings:   []ModelMapping{exact("gemini-alias", "stream_generate_content", "gemini-target", "generate_content")},
			wantOK:     true,
			wantModel:  "gemini-target",
			wantFamily: "generate_content",
			wantSource: MappingMatchModeExact,
			wantTarget: MappingMatchModeExact,
		},
		{
			name: "目标模式缺省按exact且通配目标不命中", model: "alias-x", family: "chat_completions",
			mappings: []ModelMapping{{SourceModel: "alias-*", SourceMatchMode: MappingMatchModePrefix, SourceEndpointFamily: "chat_completions", UpstreamModel: "target-*", UpstreamEndpointFamily: "chat_completions"}},
		},
		{
			name: "源模式缺省按exact", model: "alias", family: "chat_completions",
			mappings:   []ModelMapping{exact("alias", "chat_completions", "target", "chat_completions")},
			wantOK:     true,
			wantModel:  "target",
			wantFamily: "chat_completions",
			wantSource: MappingMatchModeExact,
			wantTarget: MappingMatchModeExact,
		},
		{
			name: "跨协议族不命中", model: "alias", family: "chat_completions",
			mappings: []ModelMapping{exact("alias", "chat_completions", "target", "responses")},
		},
		{
			name: "精确源到通配目标不命中", model: "alias", family: "chat_completions",
			mappings: []ModelMapping{{SourceModel: "alias", SourceMatchMode: MappingMatchModeExact, SourceEndpointFamily: "chat_completions", UpstreamModel: "target-*", UpstreamEndpointFamily: "chat_completions", TargetMatchMode: MappingMatchModePrefix}},
		},
		{
			name: "左右恒等exact不命中", model: "alias", family: "chat_completions",
			mappings: []ModelMapping{exact("alias", "chat_completions", "alias", "chat_completions")},
		},
		{
			name: "左右恒等prefix不命中", model: "alias-x", family: "chat_completions",
			mappings: []ModelMapping{prefix("alias-*", "chat_completions", "alias-*", "chat_completions")},
		},
		{
			name: "非法出站名不命中", model: "alias", family: "chat_completions",
			mappings: []ModelMapping{exact("alias", "chat_completions", "bad model", "chat_completions")},
		},
		{
			name: "空后缀prefix不命中", model: "alias-", family: "chat_completions",
			mappings: []ModelMapping{{SourceModel: "alias-*", SourceMatchMode: MappingMatchModePrefix, SourceEndpointFamily: "chat_completions", UpstreamModel: "target-*", UpstreamEndpointFamily: "chat_completions", TargetMatchMode: MappingMatchModePrefix}},
		},
		{
			name: "同长度前缀歧义拒绝", model: "ab-x", family: "chat_completions",
			mappings: []ModelMapping{
				prefix("ab-*", "chat_completions", "one-*", "chat_completions"),
				prefix("ab-*", "chat_completions", "two-*", "chat_completions"),
			},
		},
		{
			name: "无exact锚点不参与映射", model: "alias", family: "chat_completions",
			anchors:  []string{},
			mappings: []ModelMapping{exact("alias", "chat_completions", "target", "chat_completions")},
		},
		{
			name: "空请求名不命中", model: " ", family: "chat_completions",
			mappings: []ModelMapping{exact("alias", "chat_completions", "target", "chat_completions")},
		},
		{
			name: "空族不命中", model: "alias", family: "",
			mappings: []ModelMapping{exact("alias", "chat_completions", "target", "chat_completions")},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			anchors := testCase.anchors
			if anchors == nil {
				anchors = []string{"anchor"}
			}
			resolution, ok := ResolveModelMapping(testCase.model, testCase.family, anchors, testCase.mappings)
			if ok != testCase.wantOK {
				t.Fatalf("命中=%v，期望 %v：%+v", ok, testCase.wantOK, resolution)
			}
			if !ok {
				return
			}
			if resolution.OutboundModel != testCase.wantModel ||
				resolution.OutboundEndpointFamily != testCase.wantFamily ||
				resolution.SourceMatchMode != testCase.wantSource ||
				resolution.TargetMatchMode != testCase.wantTarget {
				t.Fatalf("解析结果=%+v，期望 model=%q family=%q source=%q target=%q",
					resolution, testCase.wantModel, testCase.wantFamily, testCase.wantSource, testCase.wantTarget)
			}
		})
	}
}

// TestResolveProbeViewAppliesMediaModelMapping 锁定媒体域检查形态能取得真实
// 协议族（images/tts/video_generation/embeddings/rerank），从而应用同族映射；
// 修复前 endpointFamilyForProbeMode 把这些形态统一归为 interactions，映射行
// 因源族不匹配而被跳过。
func TestResolveProbeViewAppliesMediaModelMapping(t *testing.T) {
	cases := []struct {
		mode       EndpointMode
		family     string
		source     string
		target     string
		targetMode string
	}{
		{ModeImagesJSON, "images", "img-alias", "img-upstream", "exact"},
		{ModeAudioSpeech, "tts", "tts-alias", "tts-upstream", "exact"},
		{ModeVideoCreate, "video_generation", "video-alias", "video-upstream", "exact"},
		{ModeEmbeddingsJSON, "embeddings", "embed-alias", "embed-upstream", "exact"},
		{ModeRerankJSON, "rerank", "rerank-alias", "rerank-upstream", "exact"},
	}
	for _, testCase := range cases {
		view := &View{
			ProviderCode:            "gpt",
			ProtocolCode:            "openai",
			HealthCheckModel:        testCase.source,
			HealthCheckEndpointMode: string(testCase.mode),
			SupportedModels:         []string{testCase.source},
			NormalizeEndpointModes:  map[EndpointMode]bool{testCase.mode: true},
			ModelMappings: []ModelMapping{{
				SourceModel:            testCase.source,
				SourceEndpointFamily:   testCase.family,
				UpstreamModel:          testCase.target,
				TargetMatchMode:        testCase.targetMode,
				UpstreamEndpointFamily: testCase.family,
			}},
		}
		routed, mode, model, err := resolveProbeView(view)
		if err != nil {
			t.Fatalf("%s: %v", testCase.mode, err)
		}
		if mode != testCase.mode || model != testCase.target ||
			routed.HealthCheckEndpointMode != string(testCase.mode) || routed.HealthCheckModel != testCase.target {
			t.Fatalf("%s: routed mode=%s model=%s view=%+v", testCase.mode, mode, model, routed)
		}
	}
}
