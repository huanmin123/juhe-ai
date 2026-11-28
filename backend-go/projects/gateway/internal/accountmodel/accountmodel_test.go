package accountmodel

import (
	"errors"
	"strings"
	"testing"
)

func mapping(source, sourceMode, sourceFamily, target, targetMode, targetFamily string, enabled bool) Mapping {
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

// TestResolveExactDirectBeatsMapping：精确支持项直连优先于精确映射（§6.4 第
// 1/2 步顺序），即使映射源与请求名相同。
func TestResolveExactDirectBeatsMapping(t *testing.T) {
	resolution, ok := Resolve(
		"gpt-x", "chat_completions",
		[]string{"gpt-x"},
		nil,
		[]Mapping{mapping("gpt-x", "exact", "chat_completions", "upstream-x", "exact", "chat_completions", true)},
	)
	if !ok {
		t.Fatalf("expected direct hit")
	}
	if resolution.MatchKind != MatchKindDirect || resolution.OutboundModel != "gpt-x" || resolution.MatchMode != MatchModeExact {
		t.Fatalf("resolution = %+v", resolution)
	}
	if resolution.MappingIndex != -1 {
		t.Fatalf("direct resolution MappingIndex = %d, want -1", resolution.MappingIndex)
	}
}

// TestResolveExactMapping：无直连声明时精确映射命中，出站名固定目标名。
func TestResolveExactMapping(t *testing.T) {
	resolution, ok := Resolve(
		"company-video", "video_generation",
		[]string{"seedance-1.0"},
		nil,
		[]Mapping{mapping("company-video", "exact", "video_generation", "wan3.0-video", "exact", "video_generation", true)},
	)
	if !ok {
		t.Fatalf("expected mapping hit")
	}
	if resolution.MatchKind != MatchKindMapping || resolution.OutboundModel != "wan3.0-video" {
		t.Fatalf("resolution = %+v", resolution)
	}
	if resolution.MappingIndex != 0 || resolution.SourceMatchMode != MatchModeExact || resolution.TargetMatchMode != MatchModeExact {
		t.Fatalf("resolution = %+v", resolution)
	}
	if resolution.SourceEndpointFamily != "video_generation" || resolution.TargetEndpointFamily != "video_generation" {
		t.Fatalf("resolution = %+v", resolution)
	}
}

// TestResolveExactMappingRequiresRequestedFamily：源族不等于请求族的映射不命中。
func TestResolveExactMappingRequiresRequestedFamily(t *testing.T) {
	if _, ok := Resolve("company-video", "tts", nil, nil,
		[]Mapping{mapping("company-video", "exact", "video_generation", "wan3.0-video", "exact", "video_generation", true)}); ok {
		t.Fatalf("mapping with different source family must not hit")
	}
}

// TestResolveLongestPrefixWins：最长前缀优先于较短前缀，支持项与映射同场竞争。
func TestResolveLongestPrefixWins(t *testing.T) {
	resolution, ok := Resolve(
		"company-video-hd", "video_generation",
		[]string{"seedance-1.0"},
		[]string{"company-*"},
		[]Mapping{mapping("company-video-*", "prefix", "video_generation", "wan3.0-*", "prefix", "video_generation", true)},
	)
	if !ok {
		t.Fatalf("expected hit")
	}
	if resolution.OutboundModel != "wan3.0-hd" || resolution.MatchKind != MatchKindMapping || resolution.MappingIndex != 0 {
		t.Fatalf("longer mapping prefix must win: %+v", resolution)
	}

	direct, ok := Resolve(
		"wan3.0-pro", "video_generation",
		[]string{"seedance-1.0"},
		[]string{"wan3.0-*"},
		[]Mapping{mapping("wan3.0-", "prefix", "video_generation", "other-", "prefix", "video_generation", true)},
	)
	if !ok {
		t.Fatalf("expected hit")
	}
	if direct.MatchKind != MatchKindDirect || direct.OutboundModel != "wan3.0-pro" || direct.MatchMode != MatchModePrefix {
		t.Fatalf("longer direct prefix must win: %+v", direct)
	}
}

// TestResolvePrefixEmptySuffixNotHit：请求名等于前缀体（后缀为空）不命中。
func TestResolvePrefixEmptySuffixNotHit(t *testing.T) {
	if _, ok := Resolve("company-", "video_generation", nil, []string{"company-*"}, nil); ok {
		t.Fatalf("empty suffix must not hit prefix support")
	}
	if _, ok := Resolve("company-", "video_generation", nil, nil,
		[]Mapping{mapping("company-*", "prefix", "video_generation", "wan3.0-*", "prefix", "video_generation", true)}); ok {
		t.Fatalf("empty suffix must not hit prefix mapping")
	}
}

// TestResolvePrefixToExactMapping：通配→精确映射出站名固定目标名，不拼后缀。
func TestResolvePrefixToExactMapping(t *testing.T) {
	resolution, ok := Resolve(
		"company-long-name", "chat_completions",
		[]string{"anchor"},
		nil,
		[]Mapping{mapping("company-*", "prefix", "chat_completions", "fixed-upstream", "exact", "chat_completions", true)},
	)
	if !ok {
		t.Fatalf("expected mapping hit")
	}
	if resolution.OutboundModel != "fixed-upstream" || resolution.TargetMatchMode != MatchModeExact || resolution.SourceMatchMode != MatchModePrefix {
		t.Fatalf("resolution = %+v", resolution)
	}
}

// TestResolvePrefixToPrefixReplacement：§6.3 示例——company-* → wan3.0-* 的
// 非空后缀替换；计价/记账按替换后的具体名。
func TestResolvePrefixToPrefixReplacement(t *testing.T) {
	resolution, ok := Resolve(
		"company-video", "video_generation",
		[]string{"seedance-1.0"},
		[]string{"wan3.0-*"},
		[]Mapping{mapping("company-*", "prefix", "video_generation", "wan3.0-*", "prefix", "video_generation", true)},
	)
	if !ok {
		t.Fatalf("expected mapping hit")
	}
	if resolution.OutboundModel != "wan3.0-video" {
		t.Fatalf("outbound = %q, want wan3.0-video", resolution.OutboundModel)
	}
	if resolution.MatchKind != MatchKindMapping || resolution.MatchMode != MatchModePrefix || resolution.MappingIndex != 0 {
		t.Fatalf("resolution = %+v", resolution)
	}
}

// TestResolveProtectCharsNotWildcard：`%`/`_` 是字面字符，不按 LIKE 通配解释。
func TestResolveProtectCharsNotWildcard(t *testing.T) {
	if _, ok := Resolve("companyXvideo", "video_generation", []string{"anchor"}, []string{"company%*"}, nil); ok {
		t.Fatalf("%% must be literal, not a wildcard")
	}
	if _, ok := Resolve("company-video", "video_generation", []string{"anchor"}, []string{"company_*"}, nil); ok {
		t.Fatalf("_ must match literally: company_* does not prefix company-video")
	}
	hit, ok := Resolve("company_video", "video_generation", []string{"anchor"}, []string{"company_*"}, nil)
	if !ok || hit.OutboundModel != "company_video" {
		t.Fatalf("literal underscore prefix must hit: %+v ok=%v", hit, ok)
	}
}

// TestResolveAmbiguousLongestPrefixRejected：同最长前缀两个声明（支持项与
// 映射源同体，§6.2 禁止的重叠非法数据）返回 false，不得任选其一。
func TestResolveAmbiguousLongestPrefixRejected(t *testing.T) {
	if _, ok := Resolve(
		"company-video", "video_generation",
		[]string{"seedance-1.0"},
		[]string{"company-*"},
		[]Mapping{mapping("company-*", "prefix", "video_generation", "wan3.0-*", "prefix", "video_generation", true)},
	); ok {
		t.Fatalf("ambiguous longest prefix must return false")
	}
}

// TestResolveDisabledAndInvalidRowsSkipped：停用行、exact→prefix 映射、恒等
// 改写、族 pair 越界、非法模式的行都跳过，不影响其它候选。
func TestResolveDisabledAndInvalidRowsSkipped(t *testing.T) {
	rows := []Mapping{
		mapping("company-video", "exact", "video_generation", "off-*", "exact", "video_generation", false),
		mapping("company-a", "exact", "video_generation", "wan-*", "prefix", "video_generation", true),  // exact→prefix
		mapping("company-b", "exact", "video_generation", "company-b", "exact", "video_generation", true), // 恒等
		mapping("company-c", "prefix", "video_generation", "company-c-*", "prefix", "video_generation", true), // prefix 恒等
		mapping("company-d", "exact", "video_generation", "up-d", "exact", "messages", true),              // 跨族越界
		mapping("company-e", "exact", "count_tokens", "up-e", "exact", "count_tokens", true),              // 源族不在可接受集
		mapping("company-f", "sideways", "video_generation", "up-f", "exact", "video_generation", true),   // 模式词表外
	}
	if _, ok := Resolve("company-video", "video_generation", nil, nil, rows); ok {
		t.Fatalf("disabled row must be skipped")
	}
	for _, requested := range []string{"company-a", "company-b", "company-c", "company-d", "company-e", "company-f"} {
		if _, ok := Resolve(requested, "video_generation", nil, nil, rows); ok {
			t.Fatalf("invalid row %s must be skipped", requested)
		}
	}
	// 恒等但跨族（Gemini stream→generate 归一）不是恒等，放行。
	resolution, ok := Resolve("company-g", "stream_generate_content", []string{"anchor"}, nil,
		[]Mapping{mapping("company-g", "exact", "stream_generate_content", "company-g", "exact", "generate_content", true)})
	if !ok || resolution.OutboundModel != "company-g" || resolution.TargetEndpointFamily != "generate_content" {
		t.Fatalf("gemini normalization pair must resolve: %+v ok=%v", resolution, ok)
	}
}

// TestResolveIllegalOutboundRejected：替换产物（固定目标名或拼接结果）非法时
// 该行不合格，不出站。
func TestResolveIllegalOutboundRejected(t *testing.T) {
	rows := []Mapping{
		mapping("company-a", "exact", "chat_completions", "bad name", "exact", "chat_completions", true),   // 空白
		mapping("company-b", "exact", "chat_completions", "a..b", "exact", "chat_completions", true),       // .. 路径段
		mapping("company-c", "exact", "chat_completions", "up*c", "exact", "chat_completions", true),       // 星号
		mapping("company-d", "prefix", "chat_completions", "bad name-", "prefix", "chat_completions", true), // 拼接产物非法
		mapping("", "exact", "chat_completions", "", "exact", "chat_completions", true),                    // 空目标
	}
	for _, requested := range []string{"company-a", "company-b", "company-c", "company-d"} {
		if _, ok := Resolve(requested, "chat_completions", nil, nil, rows); ok {
			t.Fatalf("illegal outbound for %s must be rejected", requested)
		}
	}
	// prefix 直连出站名 = 请求名本身；请求名非法（含星号）时不命中。
	if _, ok := Resolve("company-*", "chat_completions", []string{"anchor"}, []string{"company-*"}, nil); ok {
		t.Fatalf("illegal requested name must not resolve via prefix direct")
	}
	// 超长出站名（>256 bytes）拒绝。
	longTarget := "up-" + strings.Repeat("a", 300)
	if _, ok := Resolve("company-e", "chat_completions", nil, nil,
		[]Mapping{mapping("company-e", "exact", "chat_completions", longTarget, "exact", "chat_completions", true)}); ok {
		t.Fatalf("overlong outbound must be rejected")
	}
}

// TestResolveNoHit：无命中返回 false（§6.4 第 4 步）。
func TestResolveNoHit(t *testing.T) {
	if _, ok := Resolve("unknown", "chat_completions", []string{"gpt-x"}, []string{"wan-*"}, nil); ok {
		t.Fatalf("expected no hit")
	}
	if _, ok := Resolve("", "chat_completions", []string{"gpt-x"}, nil, nil); ok {
		t.Fatalf("empty requested model must not hit")
	}
	if _, ok := Resolve("  ", "chat_completions", []string{"gpt-x"}, nil, nil); ok {
		t.Fatalf("blank requested model must not hit")
	}
}

// TestResolveEmptyRequestedFamilyDirectStillWorks：直连声明不按请求族收窄
// （族收窄只作用于映射源，§8 声明收窄口径）。
func TestResolveEmptyRequestedFamilyDirectStillWorks(t *testing.T) {
	resolution, ok := Resolve("gpt-x", "", []string{"gpt-x"}, nil, nil)
	if !ok || resolution.OutboundModel != "gpt-x" {
		t.Fatalf("direct hit must not require requested family: %+v ok=%v", resolution, ok)
	}
}

// TestResolvePrefixMappingSourceFamilyMismatch：prefix 映射源族不等于请求族不命中。
func TestResolvePrefixMappingSourceFamilyMismatch(t *testing.T) {
	if _, ok := Resolve("company-video", "tts", nil, nil,
		[]Mapping{mapping("company-*", "prefix", "video_generation", "wan3.0-*", "prefix", "video_generation", true)}); ok {
		t.Fatalf("prefix mapping with different source family must not hit")
	}
}

// TestValidateRequestModelName 覆盖入口 400 词表：空、含星、控制字符、..、
// 白名单外、超长；合法名通过。
func TestValidateRequestModelName(t *testing.T) {
	valid := []string{"gpt-4o", "models/gemini-2.0-flash", "volc/doubao_seed_tts:2.0", "a@b+c", "  gpt-x  "}
	for _, name := range valid {
		if err := ValidateRequestModelName(name); err != nil {
			t.Fatalf("ValidateRequestModelName(%q) = %v, want nil", name, err)
		}
	}
	invalid := []string{
		"",
		"   ",
		"ab*cd",
		"*",
		"a..b",
		"..",
		"a b",
		"line\nbreak",
		"tab\there",
		"del\x7f",
		"全角＊",
		strings.Repeat("a", 257),
	}
	for _, name := range invalid {
		err := ValidateRequestModelName(name)
		if err == nil {
			t.Fatalf("ValidateRequestModelName(%q) = nil, want error", name)
		}
		if !errors.Is(err, ErrInvalidRequestModelName) {
			t.Fatalf("ValidateRequestModelName(%q) error not wrapping sentinel: %v", name, err)
		}
	}
}

// TestPrefixPatternBody：prefix 模式语法边界（末尾单星、星前非空、体内无星）。
func TestPrefixPatternBody(t *testing.T) {
	if body, ok := PrefixPatternBody("company-*"); !ok || body != "company-" {
		t.Fatalf("PrefixPatternBody(company-*) = %q %v", body, ok)
	}
	for _, pattern := range []string{"", "*", "company-", "a*b*", "**", "a**"} {
		if _, ok := PrefixPatternBody(pattern); ok {
			t.Fatalf("PrefixPatternBody(%q) must be invalid", pattern)
		}
	}
}

// TestIsValidOutboundName：具体出站名边界与字面 `%`/`_`/`@`/`+`/`:`/`/`。
func TestIsValidOutboundName(t *testing.T) {
	valid := []string{"gpt-4o", "models/gemini-2.0-flash", "a_b.c-d", "x@y+z:w"}
	for _, name := range valid {
		if !IsValidOutboundName(name) {
			t.Fatalf("IsValidOutboundName(%q) = false, want true", name)
		}
	}
	invalid := []string{"", "*", "a*b", "a..b", "a b", "full-width＊", strings.Repeat("a", 257)}
	for _, name := range invalid {
		if IsValidOutboundName(name) {
			t.Fatalf("IsValidOutboundName(%q) = true, want false", name)
		}
	}
}

// TestDeclares 覆盖“可见声明”口径（区别于可执行语义）：目标非法/恒等/跨族
// 的启用映射仍算声明；停用映射不算；另一源族不算；prefix 源命中算。
func TestDeclares(t *testing.T) {
	rows := []Mapping{
		// 目标不可解析（目标名非法）但启用 → 仍构成声明。
		mapping("company-a", "exact", "chat_completions", "bad name", "exact", "chat_completions", true),
		// 恒等改写（非法数据）→ 仍构成声明（可执行性归硬过滤）。
		mapping("company-b", "exact", "chat_completions", "company-b", "exact", "chat_completions", true),
		// family pair 越界（非法数据）→ 仍构成声明。
		mapping("company-c", "exact", "chat_completions", "up-c", "exact", "messages", true),
		// 停用 → 不构成声明。
		mapping("company-d", "exact", "chat_completions", "up-d", "exact", "chat_completions", false),
		// 另一源族 → 对本请求族不构成声明。
		mapping("company-e", "exact", "tts", "up-e", "exact", "tts", true),
		// prefix 源命中 → 构成声明（目标是否可解析不校验）。
		mapping("company-f-*", "prefix", "chat_completions", "", "exact", "chat_completions", true),
	}
	// exact 锚点守卫（§5.3）： Declares/Resolve 均要求账户至少一个 exact 支
	// 持项，纯通配集合不参与声明与解析。
	if !Declares("company-a", "chat_completions", []string{"anchor"}, nil, rows) {
		t.Fatalf("declaration requires exact anchor path")
	}
	for _, requested := range []string{"company-a", "company-b", "company-c", "company-f-anything"} {
		if !Declares(requested, "chat_completions", []string{"anchor"}, nil, rows) {
			t.Fatalf("Declares(%q) = false, want true", requested)
		}
	}
	for _, requested := range []string{"company-d", "company-e"} {
		if Declares(requested, "chat_completions", []string{"anchor"}, nil, rows) {
			t.Fatalf("Declares(%q) = true, want false", requested)
		}
	}
	// 支持项声明：exact 字面与 prefix 命中。
	if !Declares("gpt-x", "chat_completions", []string{"gpt-x"}, nil, nil) {
		t.Fatalf("exact support must declare")
	}
	if !Declares("wan3.0-hd", "chat_completions", []string{"seedance-1.0"}, []string{"wan3.0-*"}, nil) {
		t.Fatalf("prefix support must declare")
	}
	if Declares("wan3.0-", "chat_completions", []string{"seedance-1.0"}, []string{"wan3.0-*"}, nil) {
		t.Fatalf("empty suffix must not declare")
	}
	// 纯通配集合（无 exact 锚点）：Resolve 与 Declares 均不命中/不声明。
	if _, ok := Resolve("wan3.0-hd", "chat_completions", nil, []string{"wan3.0-*"}, nil); ok {
		t.Fatalf("pure wildcard account must not resolve")
	}
	if Declares("wan3.0-hd", "chat_completions", nil, []string{"wan3.0-*"}, nil) {
		t.Fatalf("pure wildcard account must not declare")
	}
	if Declares("", "chat_completions", []string{"gpt-x"}, nil, nil) {
		t.Fatalf("empty requested model must not declare")
	}
	// §8「不可映射族只由支持项声明」：源族在可接受集之外（count_tokens 等）
	// 的映射行即使与请求族相等也不构成声明。
	unmappableFamily := []Mapping{mapping("count-me", "exact", "count_tokens", "up-count", "exact", "count_tokens", true)}
	if Declares("count-me", "count_tokens", nil, nil, unmappableFamily) {
		t.Fatalf("mapping with unmappable source family must not declare")
	}
	if !Declares("count-me", "count_tokens", []string{"count-me"}, nil, unmappableFamily) {
		t.Fatalf("support item must still declare for unmappable family")
	}
}

// TestResolveVsDeclares：同一行集合上声明与可执行的分歧——声明命中但目标
// 不可执行时 Resolve 返回 false（该候选不合格），Declares 返回 true（503 侧）。
func TestResolveVsDeclares(t *testing.T) {
	rows := []Mapping{mapping("company-a", "exact", "chat_completions", "bad name", "exact", "chat_completions", true)}
	if !Declares("company-a", "chat_completions", []string{"anchor"}, nil, rows) {
		t.Fatalf("declaration must hold")
	}
	if _, ok := Resolve("company-a", "chat_completions", []string{"anchor"}, nil, rows); ok {
		t.Fatalf("resolution must fail on illegal outbound")
	}
}

// TestIsProtocolEquivalentFamilyPair：10 pair 矩阵的家族判定。
func TestIsProtocolEquivalentFamilyPair(t *testing.T) {
	families := []string{FamilyChatCompletions, FamilyResponses, FamilyMessages, FamilyGenerateContent,
		FamilyVideoGeneration, FamilyTts, FamilyImages, FamilyEmbeddings, FamilyRerank}
	for _, family := range families {
		if !IsProtocolEquivalentFamilyPair(family, family) {
			t.Fatalf("same-family pair %s must be allowed", family)
		}
	}
	if !IsProtocolEquivalentFamilyPair(FamilyStreamGenerateContent, FamilyGenerateContent) {
		t.Fatalf("gemini stream normalization pair must be allowed")
	}
	if IsProtocolEquivalentFamilyPair(FamilyGenerateContent, FamilyStreamGenerateContent) {
		t.Fatalf("reverse gemini pair must be rejected")
	}
	if IsProtocolEquivalentFamilyPair(FamilyChatCompletions, FamilyMessages) {
		t.Fatalf("cross-protocol pair must be rejected")
	}
}
