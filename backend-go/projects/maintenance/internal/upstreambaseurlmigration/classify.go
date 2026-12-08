// Package upstreambaseurlmigration 实现「上游 Base URL 版本根语义 v3」的存量
// 数据迁移（供应商与上游协议面重构设计 R2/R3；R6 origin 特例经 2026-12-06
// 用户裁决反转）：
//
//	v3 契约：最终上游 URL = TrimRight(base_url, "/") + 无前缀操作路径，因此
//	Base URL 必须自带版本根（/v1、/api/v3、/api/plan/v3、/api/coding/v3、
//	/api/paas/v4、/anthropic/v1、/v1beta、/v1beta/openai）。qwen_dashscope
//	不再有 origin 特例：用户按能力域填服务根版本根——chat/embedding 行
//	/compatible-mode/v1、video/audio/rerank 行 /api/v1（单源取
//	contracts.PresetDefaultBaseURLForDomain，未知域回落 preset 级默认）。
//
// 本文件承载分类与回填规则的纯函数实现（零 I/O，表驱动可测）：
//   - 家族判定：连接行按 connection_preset_code；账户凭据按供应商与协议档案
//     合成 preset 提示（vendor+protocol → registry preset 常量）；
//   - 逐值分类（幂等）：空值按能力域感知的 registry 默认回填（generic 无默认
//     → 复核桶）、裸 origin 保留 scheme+host 只补域根、已合规（保留后缀 /
//     registry 默认 / qwen 域根）不变、其余非空值进人工复核桶（不改数据，
//     仅 manifest 记录）。
package upstreambaseurlmigration

import (
	"net/url"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
)

// RuleVersion 是分类规则版本；manifest 携带，规则语义变化时递增。
// 2026-12-06 起 3（用户裁决反转 v2 R6 origin 特例）：qwen_dashscope 按
// 行能力域回填服务根版本根（chat/embedding → /compatible-mode/v1、
// video/audio/rerank → /api/v1），裸 origin 不再是合规终态。
const RuleVersion = 3

// Family 是版本根迁移的家族词表（任务契约的五个判定族 + 无规则族）。
type Family string

const (
	FamilyOpenAI    Family = "openai"
	FamilyAnthropic Family = "anthropic"
	FamilyGemini    Family = "gemini"
	FamilyQwen      Family = "qwen"
	FamilyArk       Family = "volcengine_ark"
	// FamilyNone 表示该 preset 不在版本根契约词表内（volcengine_openspeech、
	// 未知 preset）：registry 默认值原样保留，其余值进复核桶，绝不猜测改写。
	FamilyNone Family = ""
)

// Disposition 是单行分类结果词表。
type Disposition string

const (
	DispositionUnchanged Disposition = "unchanged" // 已合规，不改
	DispositionRewrite   Disposition = "rewrite"   // 就地改写（补版本根 / 剥 qwen 后缀 / 规整尾斜杠）
	DispositionFill      Disposition = "fill"      // 空值 → registry 默认
	DispositionReview    Disposition = "review"    // 人工复核桶：不改数据，manifest 记录
)

// ReviewReason 是复核桶的原因词表。
type ReviewReason string

const (
	ReviewNonconforming ReviewReason = "nonconforming_path" // 非空值不在家族版本根词表内
	ReviewInvalidURL    ReviewReason = "invalid_url"        // 非绝对 http/https URL / 带 userinfo/query/fragment
	ReviewUnknownPreset ReviewReason = "unknown_preset"     // preset 无版本根规则且值非 registry 默认
	ReviewNoDefault     ReviewReason = "no_registry_default"
	ReviewDecryptFailed ReviewReason = "credential_decrypt_failed"
)

// ChangeReason 是改写/回填的原因词表（manifest 逐行披露）。
type ChangeReason string

const (
	ReasonAppendVersionRoot   ChangeReason = "append_version_root" // 裸 origin 补版本根
	ReasonNormalizeSlash      ChangeReason = "normalize_trailing_slash"
	ReasonFillRegistryDefault ChangeReason = "fill_registry_default"
)

// FamilyForPreset 返回连接 preset 的家族。
func FamilyForPreset(preset string) Family {
	switch preset {
	case contracts.PresetGPTOpenAIV1, contracts.PresetXAIOpenAIV1, contracts.PresetDeepSeekOpenAIV1,
		contracts.PresetMiniMaxMedia, contracts.PresetMiniMaxOpenAIV1, contracts.PresetGLMGeneralOpenAIV1,
		contracts.PresetAnthropicOpenAIV1, contracts.PresetMoonshotOpenAIV1,
		contracts.PresetGeminiOpenAIChatV1Beta:
		return FamilyOpenAI
	case contracts.PresetAnthropicV1, contracts.PresetDeepSeekAnthropicV1,
		contracts.PresetGLMCodingAnthropicV1, contracts.PresetMiniMaxAnthropicV1,
		contracts.PresetVolcengineAnthropicV1, contracts.PresetQwenAnthropicV1,
		contracts.PresetMoonshotAnthropicV1:
		return FamilyAnthropic
	case contracts.PresetGeminiNativeV1Beta:
		return FamilyGemini
	case contracts.PresetQwenDashScope:
		return FamilyQwen
	case contracts.PresetVolcengineArk:
		return FamilyArk
	default:
		return FamilyNone
	}
}

// accountDefaultPreset 是账户级 (connection_driver_code, 派生协议家族) → registry preset
// 提示的固定表（账户行不存 preset；凭据 base_url 的家族与空值回填按供应商与
// 协议档案推导，protocol_code 列自 revision 38 起由连接行 surface 派生。
// glm 的 openai 协议账户按 general 档案根 /api/paas/v4 处理，
// coding 连接的根由连接行各自的 preset 承载）。generic_http 已随通用连接器
// 退役，空 vendor 不再有默认 preset。
var accountDefaultPreset = map[string]map[string]string{
	"gpt":        {"openai": contracts.PresetGPTOpenAIV1},
	"xai":        {"openai": contracts.PresetXAIOpenAIV1},
	"deepseek":   {"openai": contracts.PresetDeepSeekOpenAIV1, "anthropic": contracts.PresetDeepSeekAnthropicV1},
	"anthropic":  {"anthropic": contracts.PresetAnthropicV1, "openai": contracts.PresetAnthropicOpenAIV1},
	"gemini":     {"gemini": contracts.PresetGeminiNativeV1Beta, "openai": contracts.PresetGeminiOpenAIChatV1Beta},
	"glm":        {"openai": contracts.PresetGLMGeneralOpenAIV1, "anthropic": contracts.PresetGLMCodingAnthropicV1},
	"minimax":    {"openai": contracts.PresetMiniMaxOpenAIV1, "anthropic": contracts.PresetMiniMaxAnthropicV1},
	"volcengine": {"openai": contracts.PresetVolcengineArk, "anthropic": contracts.PresetVolcengineAnthropicV1},
	"qwen":       {"openai": contracts.PresetQwenDashScope, "anthropic": contracts.PresetQwenAnthropicV1},
	"moonshot":   {"openai": contracts.PresetMoonshotOpenAIV1, "anthropic": contracts.PresetMoonshotAnthropicV1},
}

// AccountPresetHint 由账户的供应商与协议档案合成 registry preset 提示；未知
// 组合返回空串（家族为 FamilyNone，只保留 registry 默认值、其余进复核桶）。
func AccountPresetHint(vendorCode, protocolCode string) string {
	if byProtocol, known := accountDefaultPreset[strings.TrimSpace(vendorCode)]; known {
		return byProtocol[strings.TrimSpace(protocolCode)]
	}
	return ""
}

// bareOriginRoot 返回 (家族, preset) 裸 origin 应补的版本根。openai 族内
// glm / gemini-openai-chat 档案与 anthropic 族各兼容层的版本根都不是 /v1，
// 按 registry 默认值的路径段落根（任务契约「补 /v1」对这些档案落地为其
// registry 版本根，避免写出 open.bigmodel.cn/v1、api.moonshot.cn/v1 这类
// 不存在的端点）。
func bareOriginRoot(family Family, preset string) string {
	switch family {
	case FamilyAnthropic:
		switch preset {
		case contracts.PresetDeepSeekAnthropicV1, contracts.PresetMiniMaxAnthropicV1,
			contracts.PresetMoonshotAnthropicV1:
			return "/anthropic/v1"
		case contracts.PresetGLMCodingAnthropicV1:
			return "/api/anthropic/v1"
		case contracts.PresetQwenAnthropicV1:
			return "/apps/anthropic/v1"
		case contracts.PresetVolcengineAnthropicV1:
			return "/api/compatible/v1"
		default:
			return "/v1"
		}
	case FamilyGemini:
		return "/v1beta"
	case FamilyArk:
		return "/api/v3"
	case FamilyOpenAI:
		switch preset {
		case contracts.PresetGLMGeneralOpenAIV1:
			return "/api/paas/v4"
		case contracts.PresetGeminiOpenAIChatV1Beta:
			return "/v1beta/openai"
		default:
			return "/v1"
		}
	default:
		return ""
	}
}

// familyKeepSuffixes 是家族已合规版本根后缀集合（对 TrimRight "/" 后的值做
// 大小写不敏感后缀匹配；anthropic 契约明确大小写不敏感，全族同规）。
func familyKeepSuffixes(family Family) []string {
	switch family {
	case FamilyOpenAI:
		// 方舟 Plan 套餐根（/api/plan/v3、/api/coding/v3）是真实官方版本根，
		// 账户无论挂在哪个 openai 系供应商档案下都直拼可达，识别为已合规。
		return []string{"/v1", "/api/paas/v4", "/api/coding/paas/v4", "/v1beta/openai", "/api/plan/v3", "/api/coding/v3"}
	case FamilyAnthropic:
		return []string{"/v1"}
	case FamilyGemini:
		return []string{"/v1beta"}
	case FamilyArk:
		// 经典按量根之外，方舟 Agent Plan（/api/plan/v3）与 Coding Plan
		//（/api/coding/v3）套餐是官方并行的版本根形态，已合规不进复核桶。
		return []string{"/api/v3", "/api/plan/v3", "/api/coding/v3"}
	default:
		return nil
	}
}

// Classification 是单值分类结果（纯函数输出）。
type Classification struct {
	Family       Family
	Disposition  Disposition
	NewValue     string       // Rewrite / Fill 时的新值（无尾斜杠规整）；其余为空
	ChangeReason ChangeReason // Rewrite / Fill 的原因；其余为空
	ReviewReason ReviewReason // 仅 Review；其余为空
}

// ClassifyBaseURL 按 (preset, domain, 原始值) 分类一条 base_url（幂等：对返
// 回的新值重跑必然 unchanged）。domain 是 accounts.capability_domain 能力域
// 六值词表（未知/空值合法，内部回落 preset 级默认）。fillDefault 传能力域感
// 知的 registry 默认（调用方 = contracts.PresetDefaultBaseURLForDomain(
// preset, domain)），空值回填与默认值等值判定使用。
func ClassifyBaseURL(preset, domain, fillDefault, raw string) Classification {
	family := FamilyForPreset(preset)
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		switch family {
		case FamilyNone:
			return Classification{Family: family, Disposition: DispositionReview, ReviewReason: ReviewUnknownPreset}
		default:
			// v3：qwen 空值与其他族同规——按能力域感知默认回填（R6 origin
			// 特例已随 2026-12-06 用户裁决反转，origin 不再是合规终态）。
			if strings.TrimSpace(fillDefault) == "" {
				return Classification{Family: family, Disposition: DispositionReview, ReviewReason: ReviewNoDefault}
			}
			return Classification{Family: family, Disposition: DispositionFill,
				NewValue: strings.TrimRight(strings.TrimSpace(fillDefault), "/"), ChangeReason: ReasonFillRegistryDefault}
		}
	}
	if _, valid := canonicalBaseURL(trimmed); !valid {
		return Classification{Family: family, Disposition: DispositionReview, ReviewReason: ReviewInvalidURL}
	}
	normalized := strings.TrimRight(trimmed, "/")
	lowerNormalized := strings.ToLower(normalized)
	// 无规则家族：registry 默认值原样保留，其余进复核桶。
	if family == FamilyNone {
		if fillDefault != "" && lowerNormalized == strings.ToLower(strings.TrimRight(strings.TrimSpace(fillDefault), "/")) {
			return unchangedOrNormalize(family, trimmed, normalized)
		}
		return Classification{Family: family, Disposition: DispositionReview, ReviewReason: ReviewUnknownPreset}
	}
	// registry 默认值本身即合规（含尾斜杠变体的等值规整）。
	if fillDefault != "" && lowerNormalized == strings.ToLower(strings.TrimRight(strings.TrimSpace(fillDefault), "/")) {
		return unchangedOrNormalize(family, trimmed, normalized)
	}
	if family == FamilyQwen {
		// v3（2026-12-06 用户裁决反转 v2 剥根）：base_url 按行能力域携带服务
		// 根版本根。裸 origin 保留行内 scheme+host（自建代理 host 不替换）只
		// 补域根；已正确域根不动；对侧服务根与其他非空路径无法推断意图，一律
		// 进复核桶。
		expectedRoot := qwenDomainRootPath(preset, domain)
		if expectedRoot == "" {
			// 契约：域与 preset 回落均取不到服务根 → 复核桶。
			return Classification{Family: family, Disposition: DispositionReview, ReviewReason: ReviewNoDefault}
		}
		if isBareOrigin(normalized) {
			return Classification{Family: family, Disposition: DispositionRewrite,
				NewValue: normalized + expectedRoot, ChangeReason: ReasonAppendVersionRoot}
		}
		parsed, err := url.Parse(normalized)
		if err != nil {
			return Classification{Family: family, Disposition: DispositionReview, ReviewReason: ReviewInvalidURL}
		}
		if strings.EqualFold(parsed.EscapedPath(), expectedRoot) {
			return unchangedOrNormalize(family, trimmed, normalized)
		}
		return Classification{Family: family, Disposition: DispositionReview, ReviewReason: ReviewNonconforming}
	}
	for _, suffix := range familyKeepSuffixes(family) {
		if strings.HasSuffix(lowerNormalized, suffix) {
			return unchangedOrNormalize(family, trimmed, normalized)
		}
	}
	if isBareOrigin(normalized) {
		return Classification{Family: family, Disposition: DispositionRewrite,
			NewValue: normalized + bareOriginRoot(family, preset), ChangeReason: ReasonAppendVersionRoot}
	}
	return Classification{Family: family, Disposition: DispositionReview, ReviewReason: ReviewNonconforming}
}

// qwenDomainRootPath 返回 qwen_dashscope (preset, domain) 的期望服务根路径
// （单源：取 contracts.PresetDefaultBaseURLForDomain 投影 URL 的路径段，不硬
// 编码第二份根表；未知/空域由其内部回落 preset 级默认）。取不到返回空串，由
// 调用方进复核桶。
func qwenDomainRootPath(preset, domain string) string {
	target := contracts.PresetDefaultBaseURLForDomain(preset, domain)
	if strings.TrimSpace(target) == "" {
		return ""
	}
	parsed, err := url.Parse(strings.TrimSpace(target))
	if err != nil {
		return ""
	}
	return parsed.Path
}

// unchangedOrNormalize 返回不变分类；仅当原值带尾斜杠时降级为等值规整改写
// （v2 拼接按 TrimRight 执行，去尾斜杠不改变语义，但让重跑严格幂等）。
func unchangedOrNormalize(family Family, trimmed, normalized string) Classification {
	if trimmed == normalized {
		return Classification{Family: family, Disposition: DispositionUnchanged}
	}
	return Classification{Family: family, Disposition: DispositionRewrite, NewValue: normalized, ChangeReason: ReasonNormalizeSlash}
}

// canonicalBaseURL 校验绝对 http/https URL（host 必填、无 userinfo/query/
// fragment），沿用已退役的 provider connection migration 规则 12 口径。
func canonicalBaseURL(raw string) (string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false
	}
	return strings.TrimSpace(raw), true
}

// isBareOrigin 判定规整后 URL 是否裸 origin（TrimRight "/" 之后无任何路径）。
func isBareOrigin(normalized string) bool {
	parsed, err := url.Parse(normalized)
	if err != nil {
		return false
	}
	return parsed.EscapedPath() == ""
}
