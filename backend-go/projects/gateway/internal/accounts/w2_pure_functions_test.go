package accounts

// W2 纯函数测试：endpoint 模式驱动归一与兼容断言（endpoint_modes.go）、
// 上游 Base URL 安全校验（upstream_base_url.go）、可用性时间表归一与窗口
// 判定（schedule.go）。全部无副作用、可重放。

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// TestW2OpenAIImagesEndpointMode 覆盖 images_json 能力修复的写入侧契约：
// images_json 是 openai 族合法模式（显式启用可写入并被网关运行时投影保留），
// 但新账户默认集仍是四个 chat/responses 模式，images_json 不进默认集。
func TestW2OpenAIImagesEndpointMode(t *testing.T) {
	t.Run("词表与并集", func(t *testing.T) {
		if !isOpenAIEndpointMode("images_json") {
			t.Fatal("images_json 应是 openai 族合法上游接口能力")
		}
		// M1 同步音频 + M2 同步视频：词表扩至 11（audio_speech /
		// audio_transcription_json / video_create / video_get /
		// video_content / video_cancel 追加在尾部，opt-in 同 images_json）；
		// M3f 长音频任务族再扩至 15（audio_job_create / audio_job_get /
		// audio_job_content / audio_job_cancel 追加在尾部，/v1/audio/jobs
		// 创建链候选过滤消费 audio_job_create，契约 §10.2）；M5b realtime
		// 再扩至 16（realtime_session 追加在尾部，GET /v1/realtime WS 升级
		// 请求的候选过滤消费面随 WS 桥接 handler 生效，Realtime 设计 §6）；
		// 2026-11-20 协议补齐批扩至 17（embeddings_json 追加在尾部，
		// POST /v1/embeddings 候选过滤消费面）。
		if got := accountscore.OpenAIEndpointModeValues; len(got) != 17 || got[0] != "images_json" {
			t.Fatalf("openai 模式表应含 images_json 且居首：%v", got)
		}
	})
	t.Run("显式启用可写入", func(t *testing.T) {
		modes, err := normalizeOpenAIEndpointModesForWrite(opt([]any{"images_json", "chat_json"}),
			endpointModeDefaultContext{providerCode: gptVendorCode, 
				protocolCode: openAIProtocolCode, protocolVersion: openAIProtocolVersion})
		if err != nil || len(modes) != 2 || modes[0] != "images_json" || modes[1] != "chat_json" {
			t.Fatalf("images_json 显式启用应保留：%v %v", modes, err)
		}
	})
	t.Run("默认集不含 images_json", func(t *testing.T) {
		gpt := defaultOpenAIEndpointModes(endpointModeDefaultContext{providerCode: gptVendorCode})
		fallback := defaultOpenAIEndpointModes(endpointModeDefaultContext{})
		for label, defaults := range map[string][]string{"gpt": gpt, "fallback": fallback} {
			if len(defaults) != 4 || containsString(defaults, "images_json") {
				t.Fatalf("%s 新账户默认集不得包含 images_json（应保持四个 chat/responses 模式）：%v", label, defaults)
			}
		}
	})
}

func TestW2NormalizeEndpointModeList(t *testing.T) {
	known := isOpenAIEndpointMode
	defaults := []string{"chat_json"}

	t.Run("缺省键回落默认", func(t *testing.T) {
		got, err := normalizeEndpointModeList(optionalValue{}, known, defaults, "上游接口能力")
		if err != nil || len(got) != 1 || got[0] != "chat_json" {
			t.Fatalf("缺省回落不一致：%v %v", got, err)
		}
	})
	t.Run("显式 null 拒绝", func(t *testing.T) {
		if _, err := normalizeEndpointModeList(opt(nil), known, defaults, "上游接口能力"); err == nil {
			t.Fatal("显式 null 应拒绝")
		}
	})
	t.Run("非数组拒绝", func(t *testing.T) {
		_, err := normalizeEndpointModeList(opt("chat_json"), known, defaults, "上游接口能力")
		if err == nil || err.Error() != "上游接口能力必须是数组" {
			t.Fatalf("非数组错误不一致：%v", err)
		}
	})
	t.Run("不支持值与渲染", func(t *testing.T) {
		for _, item := range []any{nil, float64(3), true, "bogus"} {
			_, err := normalizeEndpointModeList(opt([]any{item}), known, defaults, "上游接口能力")
			if err == nil || !strings.Contains(err.Error(), "上游接口能力包含不支持的能力：") {
				t.Fatalf("值 %v 应拒绝：%v", item, err)
			}
		}
	})
	t.Run("空数组与去重", func(t *testing.T) {
		_, err := normalizeEndpointModeList(opt([]any{}), known, defaults, "上游接口能力")
		if err == nil || err.Error() != "上游接口能力至少选择一项" {
			t.Fatalf("空数组错误不一致：%v", err)
		}
		got, err := normalizeEndpointModeList(opt([]any{"chat_json", "chat_sse", "chat_json"}), known, defaults, "上游接口能力")
		if err != nil || len(got) != 2 || got[0] != "chat_json" || got[1] != "chat_sse" {
			t.Fatalf("去重结果不一致：%v %v", got, err)
		}
	})
	t.Run("renderUnsupportedValue", func(t *testing.T) {
		cases := map[any]string{nil: "null", "bogus": "bogus", false: "false", true: "true",
			float64(1.5): "1.5", struct{}{}: "{}"}
		for input, want := range cases {
			if got := renderUnsupportedValue(input); got != want {
				t.Fatalf("渲染不一致：%v -> %q (期望 %q)", input, got, want)
			}
		}
	})
}

func TestW2EndpointModeWriteDrivers(t *testing.T) {
	t.Run("anthropic 默认与 pin", func(t *testing.T) {
		plain := defaultAnthropicEndpointModes(endpointModeDefaultContext{})
		if len(plain) != 3 || plain[0] != "messages_json" || plain[2] != "message_token_counting" {
			t.Fatalf("anthropic 默认不一致：%v", plain)
		}
		pinned := defaultAnthropicEndpointModes(endpointModeDefaultContext{providerProtocolProfileID: deepSeekAnthropicV1ProfileID})
		if len(pinned) != 2 || pinned[0] != "messages_json" {
			t.Fatalf("deepseek pin 不一致：%v", pinned)
		}
		pinnedGLM := defaultAnthropicEndpointModes(endpointModeDefaultContext{providerProtocolProfileID: glmCodingAnthropicV1ProfileID})
		if len(pinnedGLM) != 2 {
			t.Fatalf("glm pin 不一致：%v", pinnedGLM)
		}
	})
	t.Run("gemini 驱动", func(t *testing.T) {
		got, err := normalizeGeminiEndpointModesForWrite(opt([]any{"generate_content_json", "bogus"}), endpointModeDefaultContext{})
		if err == nil {
			t.Fatalf("不支持值应拒绝：%v", got)
		}
		got, err = normalizeGeminiEndpointModesForWrite(opt([]any{"generate_content_sse"}), endpointModeDefaultContext{})
		if err != nil || len(got) != 1 {
			t.Fatalf("合法值不一致：%v %v", got, err)
		}
	})
	t.Run("deepseek anthropic pin", func(t *testing.T) {
		context := endpointModeDefaultContext{providerCode: deepSeekProviderCode,
			protocolCode: anthropicProtocolCodeConstant, protocolVersion: anthropicProtocolVersionConstant}
		got, err := normalizeDeepSeekEndpointModesForWrite(opt([]any{"messages_json"}), context)
		if err != nil || len(got) != 1 || got[0] != "messages_json" {
			t.Fatalf("messages 模式应通过：%v %v", got, err)
		}
		_, err = normalizeDeepSeekEndpointModesForWrite(opt([]any{"message_token_counting"}), context)
		if err == nil || !strings.Contains(err.Error(), "DeepSeek Anthropic 账户上游接口能力只支持") {
			t.Fatalf("count_token 应拒绝：%v", err)
		}
		// openai 协议侧普通归一。
		openAIContext := endpointModeDefaultContext{providerCode: deepSeekProviderCode,
			protocolCode: openAIProtocolCode, protocolVersion: openAIProtocolVersion}
		got, err = normalizeDeepSeekEndpointModesForWrite(opt([]any{"responses_json"}), openAIContext)
		if err != nil || len(got) != 1 {
			t.Fatalf("openai 侧应通过：%v %v", got, err)
		}
	})
	t.Run("glm pin 与 chat 限制", func(t *testing.T) {
		anthropicContext := endpointModeDefaultContext{providerCode: glmProviderCode,
			providerProtocolProfileID: glmCodingAnthropicV1ProfileID}
		got, err := normalizeGLMEndpointModesForWrite(opt([]any{"messages_sse"}), anthropicContext)
		if err != nil || len(got) != 1 {
			t.Fatalf("glm anthropic 应通过：%v %v", got, err)
		}
		_, err = normalizeGLMEndpointModesForWrite(opt([]any{"message_token_counting"}), anthropicContext)
		if err == nil || !strings.Contains(err.Error(), "智谱 GLM Coding Anthropic") {
			t.Fatalf("glm anthropic 限制错误不一致：%v", err)
		}
		generalOpenAI := endpointModeDefaultContext{providerCode: glmProviderCode,
			providerProtocolProfileID: glmGeneralOpenAIV1ProfileID,
			protocolCode:              openAIProtocolCode, protocolVersion: openAIProtocolVersion}
		_, err = normalizeGLMEndpointModesForWrite(opt([]any{"responses_json"}), generalOpenAI)
		if err == nil || !strings.Contains(err.Error(), "对话补全") {
			t.Fatalf("glm 通用限制错误不一致：%v", err)
		}
		got, err = normalizeGLMEndpointModesForWrite(opt([]any{"chat_json"}), generalOpenAI)
		if err != nil || len(got) != 1 {
			t.Fatalf("glm chat 应通过：%v %v", got, err)
		}
	})
	t.Run("moonshot 双面 driver", func(t *testing.T) {
		openAIContext := endpointModeDefaultContext{providerCode: moonshotProviderCode,
			protocolCode: openAIProtocolCode, protocolVersion: openAIProtocolVersion}
		got, err := normalizeEndpointModesForWrite(optionalValue{}, openAIContext)
		if err != nil {
			t.Fatalf("moonshot openai 缺省归一失败：%v", err)
		}
		if len(got) != 4 || got[0] != "chat_json" || got[3] != "responses_sse" {
			t.Fatalf("moonshot openai 缺省集不一致：%v", got)
		}
		got, err = normalizeEndpointModesForWrite(opt([]any{"chat_json", "responses_sse"}), openAIContext)
		if err != nil || len(got) != 2 {
			t.Fatalf("moonshot openai 合法值不一致：%v %v", got, err)
		}
		_, err = normalizeEndpointModesForWrite(opt([]any{"images_json"}), openAIContext)
		if err == nil || !strings.Contains(err.Error(), "Kimi OpenAI 账户上游接口能力只支持") {
			t.Fatalf("moonshot openai 越界值应拒绝：%v", err)
		}

		anthropicContext := endpointModeDefaultContext{providerCode: moonshotProviderCode,
			protocolCode: anthropicProtocolCodeConstant, protocolVersion: anthropicProtocolVersionConstant}
		got, err = normalizeEndpointModesForWrite(optionalValue{}, anthropicContext)
		if err != nil {
			t.Fatalf("moonshot anthropic 缺省归一失败：%v", err)
		}
		if len(got) != 2 || got[0] != "messages_json" || got[1] != "messages_sse" {
			t.Fatalf("moonshot anthropic 缺省集不一致：%v", got)
		}
		got, err = normalizeEndpointModesForWrite(opt([]any{"messages_sse"}), anthropicContext)
		if err != nil || len(got) != 1 {
			t.Fatalf("moonshot anthropic 合法值不一致：%v %v", got, err)
		}
		_, err = normalizeEndpointModesForWrite(opt([]any{"message_token_counting"}), anthropicContext)
		if err == nil || !strings.Contains(err.Error(), "Kimi Anthropic 账户上游接口能力只支持") {
			t.Fatalf("moonshot anthropic count_token 应拒绝：%v", err)
		}

		// 档案本身不选 driver：非 moonshot 厂商不得命中 moonshot 驱动（fail closed，
		// 不静默落到其他驱动）。
		mismatch := endpointModeDefaultContext{providerCode: "nosuch",
			protocolCode:              openAIProtocolCode,
			protocolVersion:           openAIProtocolVersion,
			providerProtocolProfileID: moonshotOpenAIV1ProfileID}
		if driver, err := providerAccountCredentialDriverForContext(mismatch); err != nil || driver != nil {
			t.Fatalf("moonshot 档案配未知厂商不得命中 driver：%v %v", driver, err)
		}
	})
	t.Run("未注册驱动报错", func(t *testing.T) {
		_, err := normalizeEndpointModesForWrite(opt([]any{}), endpointModeDefaultContext{providerCode: "nosuch"})
		if err == nil || !strings.Contains(err.Error(), "供应商协议档案未注册接口能力归一化") {
			t.Fatalf("未注册驱动错误不一致：%v", err)
		}
	})
}

func TestW2AssertEndpointModesCompatible(t *testing.T) {
	t.Run("openai codex", func(t *testing.T) {
		if err := assertOpenAIEndpointModesCompatible([]string{"responses_json", "responses_sse"}, ""); err != nil {
			t.Fatalf("无 clientCompatibility 约束应通过：%v", err)
		}
		err := assertOpenAIEndpointModesCompatible([]string{"chat_json"}, "codex_responses")
		if err == nil || !strings.Contains(err.Error(), "Codex Responses") {
			t.Fatalf("codex_responses 缺 sse 应拒绝：%v", err)
		}
	})
	t.Run("anthropic", func(t *testing.T) {
		if err := assertAnthropicEndpointModesCompatible([]string{"messages_json"}); err != nil {
			t.Fatalf("合法组合应通过：%v", err)
		}
		err := assertAnthropicEndpointModesCompatible([]string{"chat_json"})
		if err == nil || !strings.Contains(err.Error(), "Anthropic 账户上游接口能力不支持") {
			t.Fatalf("不支持模式应拒绝：%v", err)
		}
		err = assertAnthropicEndpointModesCompatible([]string{"message_token_counting"})
		if err == nil || !strings.Contains(err.Error(), "必须至少启用 Messages API") {
			t.Fatalf("缺 messages 应拒绝：%v", err)
		}
	})
	t.Run("gemini", func(t *testing.T) {
		if err := assertGeminiEndpointModesCompatible([]string{"generate_content_json"}); err != nil {
			t.Fatalf("合法组合应通过：%v", err)
		}
		if err := assertGeminiEndpointModesCompatible([]string{"interactions_sse"}); err != nil {
			t.Fatalf("interactions 合法组合应通过：%v", err)
		}
		err := assertGeminiEndpointModesCompatible([]string{"chat_json"})
		if err == nil || !strings.Contains(err.Error(), "Gemini 账户上游接口能力不支持") {
			t.Fatalf("不支持模式应拒绝：%v", err)
		}
		err = assertGeminiEndpointModesCompatible([]string{"count_tokens"})
		if err == nil || !strings.Contains(err.Error(), "必须至少启用 generateContent") {
			t.Fatalf("缺核心模式应拒绝：%v", err)
		}
	})
	t.Run("分发", func(t *testing.T) {
		// legacy hybrid token 直通门已随 §555 终态扫描拆除（B4④）：空 profile
		// 谓词不命中任何协议族分支，按未知协议族直通（行为与拆除前一致）。
		if err := assertEndpointModesCompatible("hybrid", "", protocolPredicateInput{}, nil); err != nil {
			t.Fatalf("hybrid token 空谓词应按未知协议族直通：%v", err)
		}
		if err := assertEndpointModesCompatible("gpt", "codex_responses",
			protocolPredicateInput{protocolCode: openAIProtocolCode, protocolVersion: openAIProtocolVersion}, []string{"chat_json"}); err == nil {
			t.Fatal("openai 分发应拒绝 codex 缺 responses_sse")
		}
		if err := assertEndpointModesCompatible("anthropic", "",
			protocolPredicateInput{protocolCode: anthropicProtocolCodeConstant, protocolVersion: anthropicProtocolVersionConstant}, nil); err == nil {
			t.Fatal("anthropic 分发应拒绝空声明集")
		}
		if err := assertEndpointModesCompatible("gemini", "",
			protocolPredicateInput{protocolCode: geminiProtocolCodeConstant, protocolVersion: geminiProtocolVersionConstant}, nil); err == nil {
			t.Fatal("gemini 分发应拒绝空声明集")
		}
		// 未知协议族直通。
		if err := assertEndpointModesCompatible("custom", "",
			protocolPredicateInput{protocolCode: "grpc", protocolVersion: "v9"}, nil); err != nil {
			t.Fatalf("未知协议族应直通：%v", err)
		}
	})
}

func TestW2PreferredHealthCheckEndpointMode(t *testing.T) {
	// 流式优先（2026-10-19 定案）：对话类首选形态一律落 _sse。
	cases := map[[2]string]string{
		{"gemini", "profile_gemini_native_v1beta"}:      "generate_content_sse",
		{"xai", "profile_xai_anthropic_v1"}:             "messages_sse",
		{"anthropic", "profile_anthropic_anthropic_v1"}: "messages_sse",
		{"gpt", "profile_gpt_openai_v1"}:                "responses_sse",
		{"deepseek", "profile_deepseek_openai_v1"}:      "chat_sse",
		{"", ""}: "chat_sse",
	}
	for input, want := range cases {
		if got := preferredHealthCheckEndpointMode(input[0], input[1]); got != want {
			t.Fatalf("preferred 不一致：%v -> %q (期望 %q)", input, got, want)
		}
	}
	t.Run("resolveDefaultHealthCheckEndpointMode", func(t *testing.T) {
		got, err := resolveDefaultHealthCheckEndpointMode("gpt", "profile_gpt_openai_v1",
			[]string{"chat_json", "responses_sse", "not_a_mode"})
		if err != nil || got != "responses_sse" {
			t.Fatalf("preferred 命中不一致：%q %v", got, err)
		}
		got, err = resolveDefaultHealthCheckEndpointMode("gpt", "", []string{"chat_sse", "responses_sse"})
		if err != nil || got != "responses_sse" {
			t.Fatalf("首选命中不一致：%q %v", got, err)
		}
		got, err = resolveDefaultHealthCheckEndpointMode("openai", "", []string{"chat_json", "responses_json"})
		if err != nil || got != "chat_json" {
			t.Fatalf("无 _sse 时回落 _json 不一致：%q %v", got, err)
		}
		got, err = resolveDefaultHealthCheckEndpointMode("deepseek", "", []string{"chat_sse"})
		if err != nil || got != "chat_sse" {
			t.Fatalf("唯一模式回退不一致：%q %v", got, err)
		}
		if _, err = resolveDefaultHealthCheckEndpointMode("gpt", "", []string{"weird_mode"}); err == nil {
			t.Fatal("无可用模式应报错")
		}
	})
	t.Run("isGeminiProviderCodeToken", func(t *testing.T) {
		if !isGeminiProviderCodeToken(" Gemini ") || isGeminiProviderCodeToken("gpt") {
			t.Fatal("gemini token 判定不一致")
		}
	})
}

func TestW2UpstreamBaseURLValidation(t *testing.T) {
	t.Run("原始字符串校验", func(t *testing.T) {
		cases := []struct {
			value   string
			message string
		}{
			{"   ", "上游 Base URL 不能为空"},
			{"https://a\u00a0.com", "上游 Base URL 不能包含空白字符"},
			{"https://a.com\x07", "上游 Base URL 不能包含控制字符"},
			{"https://a.com\\path", "上游 Base URL 不能包含反斜杠"},
		}
		for _, testCase := range cases {
			_, err := validateRawUpstreamURLString(testCase.value)
			if err == nil || !strings.Contains(err.Error(), testCase.message) {
				t.Fatalf("%q：期望 %q，实际 %v", testCase.value, testCase.message, err)
			}
		}
	})
	t.Run("原始绝对地址拆分", func(t *testing.T) {
		bad := []string{"a.com", "1https://a.com", "ht tp://a.com", "https:///x", "https://"}
		for _, value := range bad {
			if _, err := parseRawAbsoluteURLParts(value); err == nil {
				t.Fatalf("%q 应拒绝", value)
			}
		}
		parts, err := parseRawAbsoluteURLParts("https://host:8443/v1?x=1#frag")
		if err != nil {
			t.Fatalf("合法地址不应报错：%v", err)
		}
		if parts.protocol != "https:" || parts.authority != "host:8443" || parts.path != "/v1" ||
			parts.query != "?x=1" || parts.hash != "#frag" {
			t.Fatalf("拆分不一致：%+v", parts)
		}
	})
	// R8：凭据域路径校验统一为 validateUpstreamBaseURLPath（registry 公共模板
	// 后缀命中规则），版本根放行、具体接口路径拒绝。
	t.Run("openai 路径策略", func(t *testing.T) {
		if message := validateUpstreamBaseURLPath(""); message != "" {
			t.Fatalf("空路径应通过：%q", message)
		}
		if message := validateUpstreamBaseURLPath("/v1"); message != "" {
			t.Fatalf("v1 根地址应通过：%q", message)
		}
		if message := validateUpstreamBaseURLPath("/api/v3"); message != "" {
			t.Fatalf("api/v3 版本根应通过：%q", message)
		}
		if message := validateUpstreamBaseURLPath("/v1/chat/completions"); message == "" {
			t.Fatal("v1 后接口路径应拒绝")
		}
		if message := validateUpstreamBaseURLPath("/v1/chat"); message == "" {
			t.Fatal("接口路径按段前缀应拒绝")
		}
		if message := validateUpstreamBaseURLPath("/chat/completions"); message == "" {
			t.Fatal("具体接口路径应拒绝")
		}
		if message := validateUpstreamBaseURLPath("/%zz"); message == "" {
			t.Fatal("非法编码应拒绝")
		}
	})
	t.Run("路径段断言", func(t *testing.T) {
		if err := assertUpstreamPathSegments("/v1/x"); err != nil {
			t.Fatalf("普通路径应通过：%v", err)
		}
		for _, path := range []string{"/a%2Fb", "/a%5Cb", "/a/../b", "/a/./b"} {
			if err := assertUpstreamPathSegments(path); err == nil {
				t.Fatalf("%q 应拒绝", path)
			}
		}
		if err := assertUpstreamPathSegments("/%zz"); err == nil {
			t.Fatal("非法编码应拒绝")
		}
	})
	t.Run("连续斜杠检测", func(t *testing.T) {
		if !matchConsecutiveSlashes("https://a.com//x") || matchConsecutiveSlashes("/single/path") {
			t.Fatal("连续斜杠判定不一致")
		}
	})
	t.Run("安全策略", func(t *testing.T) {
		// 2026-09-19 决策：默认放行私网上游；本子测试显式恢复限制模式，
		// 验证 opt-in 拒绝路径仍然可用（拒绝文案逐字对照
		// upstream_base_url.go 的 unsafeUpstreamBaseURLMessage）。
		t.Setenv("JUHE_AI_ALLOW_PRIVATE_UPSTREAM_BASE_URLS", "false")
		upstreamSecurityOnce = sync.Once{}
		t.Cleanup(func() { upstreamSecurityOnce = sync.Once{} })
		for _, value := range []string{"http://127.0.0.1:8080/v1", "http://localhost/v1",
			"http://10.0.0.1/v1", "http://192.168.1.1/v1", "http://169.254.1.1/v1"} {
			err := assertSafeUpstreamBaseURL(value)
			if err == nil || !strings.Contains(err.Error(), "当前部署已启用私网上游限制") {
				t.Fatalf("%q 应拒绝：%v", value, err)
			}
		}
		for _, value := range []string{"https://api.openai.com/v1", "https://example.com:8443/v1"} {
			if err := assertSafeUpstreamBaseURL(value); err != nil {
				t.Fatalf("%q 应通过：%v", value, err)
			}
		}
		// 非法格式拒绝并携带策略文案。
		err := assertSafeUpstreamBaseURL("notaurl")
		if err == nil || !strings.Contains(err.Error(), "上游 Base URL") {
			t.Fatalf("非法格式应拒绝：%v", err)
		}
	})
	t.Run("私网 origin 归一", func(t *testing.T) {
		if origin, ok := normalizePrivateUpstreamOrigin("HTTP://LOCALHOST:443"); !ok || origin != "http://localhost:443" {
			t.Fatalf("origin 归一不一致：%q %v", origin, ok)
		}
		if origin, ok := normalizePrivateUpstreamOrigin("https://a.example.com"); !ok || origin != "https://a.example.com:443" {
			t.Fatalf("默认端口补全不一致：%q %v", origin, ok)
		}
		for _, bad := range []string{"", "ftp://a.com", "/only-path", "https://"} {
			if _, ok := normalizePrivateUpstreamOrigin(bad); ok {
				t.Fatalf("%q 应拒绝", bad)
			}
		}
	})
}

func TestW2ScheduleNormalization(t *testing.T) {
	// always-allow 计划对任意 UTC 时刻放行（与 m09 测试的窗口契约一致）。
	schedule, err := NormalizeSchedule(w2JSONObject(t, alwaysAllowSchedule))
	if err != nil {
		t.Fatalf("合法时间表应通过：%v", err)
	}
	status, override := ScheduleStatus(schedule, time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC))
	if !override || status != "active" {
		t.Fatalf("allow 窗口应覆写 active：%q %v", status, override)
	}
	if _, ok := NextScheduleCheckAt(schedule, time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)); !ok {
		t.Fatal("存在窗口时应给出下一次检查时间")
	}
	if raw, ok := ScheduleJSON(schedule); !ok || !strings.Contains(raw, "allow_windows") {
		t.Fatalf("计划序列化不一致：%q %v", raw, ok)
	}
	parsed, err := ParseScheduleJSON(alwaysAllowSchedule)
	if err != nil || parsed == nil {
		t.Fatalf("计划反序列化失败：%v", err)
	}

	t.Run("非法输入", func(t *testing.T) {
		for _, bad := range []any{
			"not-an-object",
			map[string]any{},
			map[string]any{"enabled": true, "mode": "weird"},
			map[string]any{"enabled": true, "mode": "allow_windows", "timezone": "NoSuch/Zone"},
			map[string]any{"enabled": true, "mode": "allow_windows", "windows": []any{map[string]any{}}},
			map[string]any{"enabled": true, "mode": "allow_windows", "windows": []any{
				map[string]any{"daysOfWeek": []any{float64(0)}, "start": "00:00", "end": "01:00"}},
			},
			map[string]any{"enabled": true, "mode": "allow_windows", "windows": []any{
				map[string]any{"daysOfWeek": []any{float64(1)}, "start": "25:00", "end": "01:00"}},
			},
		} {
			if _, err := NormalizeSchedule(bad); err == nil {
				t.Fatalf("%v 应拒绝", bad)
			}
		}
	})
	t.Run("deny 窗口覆写 disabled", func(t *testing.T) {
		denyAlways := `{"enabled":true,"timezone":"UTC","mode":"allow_windows","windows":[
			{"daysOfWeek":[1],"start":"00:00","end":"00:01"}]}`
		schedule, err := NormalizeSchedule(w2JSONObject(t, denyAlways))
		if err != nil {
			t.Fatalf("合法时间表应通过：%v", err)
		}
		// 周五 12:00 不在周一 00:00-00:01 窗口内 → 拒绝。
		friday := time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)
		status, override := ScheduleStatus(schedule, friday)
		if !override || status != "disabled" {
			t.Fatalf("deny 时刻应覆写 disabled：%q %v", status, override)
		}
		if _, ok := NextScheduleCheckAt(schedule, friday); !ok {
			t.Fatal("deny 时刻也应给出下一次检查时间")
		}
	})
}

// w2JSONObject 把 JSON 文本解析为对象（纯函数测试的输入工具）。
func w2JSONObject(t *testing.T, raw string) map[string]any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		t.Fatalf("测试 JSON 解析失败：%v", err)
	}
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("测试 JSON 不是对象：%T", value)
	}
	return object
}
