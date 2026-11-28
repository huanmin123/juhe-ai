package gatewayopenai

import (
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accountmodel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
)

// AccountModelMapping mirrors AccountModelMapping: an account-level model
// mapping row.
type AccountModelMapping struct {
	SourceModel string
	// SourceMatchMode 是映射源匹配模式（自定义模型与模型映射设计 §6.1）：
	// "exact" / "prefix"；空值按 exact 解释。
	SourceMatchMode      string
	SourceEndpointFamily string
	// UpstreamModel 是目标支持项的 upstream_model 原名：目标为 prefix 支持
	// 项时带末尾星号。
	UpstreamModel string
	// UpstreamMatchMode 是目标支持项的匹配模式；空值按 exact 解释。
	UpstreamMatchMode      string
	UpstreamEndpointFamily string
	// Enabled mirrors enabled !== false; nil counts as enabled.
	Enabled            *bool
	RuntimeSource      string
	RuntimeRouteRuleID string
}

// RuntimeAccount mirrors OpenAIModelMappingRuntimeAccount. 供应商解耦 B4 W2
// 收口：ProviderCode / ProviderProtocolProfileID / ProtocolCode /
// ProtocolVersion 过渡投影已随 hybrid 门、旧 profile 排除与 OpenAI 档案亲和
// 判定一并拆除（设计 §2 终态：映射 admissible 只由映射行决定，§5.2 矩阵外
// family 与 mode 合法性由写侧 validateEntryMappingFamilyLinkage 保证）。
// 自定义模型与模型映射设计 §6.4：解析入口消费账户支持项全集（SupportedModels
// = exact 具体名；SupportedPatterns = prefix 带星完整模式），精确直连优先于
// 映射，最长前缀在支持项与映射源之间统一取最长。
type RuntimeAccount struct {
	SupportedModels   []string
	SupportedPatterns []string
	ModelMappings     []AccountModelMapping
}

// sourceEndpointFamilies are the families eligible for model mapping
// (isAccountModelMappingSourceEndpointFamily). 词表唯一函数源在
// accountmodel.IsMappingSourceFamilyAllowed。
func isAccountModelMappingSourceEndpointFamily(value string) bool {
	return accountmodel.IsMappingSourceFamilyAllowed(value)
}

// resolveAccountModelMappings 把映射行投影到 accountmodel.Mapping（启用语义
// nil=true；模式空值按 exact 由 accountmodel 归一）。
func resolveAccountModelMappings(mappings []AccountModelMapping) []accountmodel.Mapping {
	out := make([]accountmodel.Mapping, 0, len(mappings))
	for _, mapping := range mappings {
		enabled := mapping.Enabled == nil || *mapping.Enabled
		out = append(out, accountmodel.Mapping{
			SourceModel:          mapping.SourceModel,
			SourceMatchMode:      mapping.SourceMatchMode,
			SourceEndpointFamily: mapping.SourceEndpointFamily,
			TargetModel:          mapping.UpstreamModel,
			TargetMatchMode:      mapping.UpstreamMatchMode,
			TargetEndpointFamily: mapping.UpstreamEndpointFamily,
			Enabled:              enabled,
		})
	}
	return out
}

// ResolveAccountModel 是账户内模型解析的唯一入口（自定义模型与模型映射设计
// §6.4 四步：exact 支持项直连 → 启用 exact 映射 → 最长前缀（支持项/映射源
// 同场）→ 无命中）。命中返回解析产物（OutboundModel 恒为合法具体出站名），
// 未命中返回 nil。所有调用方（候选过滤、驱动改写、记账、冻结）必须经本函数
// 或其薄封装解析，禁止复刻第二套匹配逻辑。
func ResolveAccountModel(account *RuntimeAccount, requestedModel, sourceEndpointFamily string) *accountmodel.Resolution {
	if account == nil {
		return nil
	}
	resolution, ok := accountmodel.Resolve(requestedModel, sourceEndpointFamily,
		account.SupportedModels, account.SupportedPatterns, resolveAccountModelMappings(account.ModelMappings))
	if !ok {
		return nil
	}
	return &resolution
}

// ResolveAccountModelMapping mirrors resolveOpenAIAccountModelMapping：旧调用
// 方语义保持“只返回映射命中”（nil = 无映射，按直连透传），直连支持项命中
// 不经本函数出站。实现是 ResolveAccountModel 的薄封装——匹配逻辑唯一函数源
// 在 accountmodel.Resolve；SourceModel 从命中映射行按 MappingIndex 回查。
func ResolveAccountModelMapping(account *RuntimeAccount, requestedModel, sourceEndpointFamily string) *gatewayproto.ResolvedModelMapping {
	resolution := ResolveAccountModel(account, requestedModel, sourceEndpointFamily)
	if resolution == nil || resolution.MatchKind != accountmodel.MatchKindMapping {
		return nil
	}
	sourceModel := ""
	if index := resolution.MappingIndex; index >= 0 && index < len(account.ModelMappings) {
		sourceModel = account.ModelMappings[index].SourceModel
	}
	return &gatewayproto.ResolvedModelMapping{
		SourceModel:            sourceModel,
		SourceMatchMode:        resolution.SourceMatchMode,
		SourceEndpointFamily:   resolution.SourceEndpointFamily,
		UpstreamModel:          resolution.OutboundModel,
		MatchMode:              resolution.MatchMode,
		TargetMatchMode:        resolution.TargetMatchMode,
		UpstreamEndpointFamily: resolution.TargetEndpointFamily,
	}
}

// IsAdmissibleModelMapping 判定单条账户模型映射行在给定账户（模型事实主体）
// 上是否为运行时可执行的映射：启用 + 源端点族在可接受集 + 非恒等改写 + 运行
// 时转换矩阵支持（网关模型列表账户并集设计 4.2）。prefix 行同样适用：恒等
// 按前缀体比较，精确→通配（无后缀可接）不可执行。与 accountmodel.Resolve
// 的行有效性判定共享同一词表（accountmodel 常量与函数），禁止在任何调用方
// 复刻第二份判定。判定只依赖映射行，可静态执行；account 为 nil 时无模型事实
// 主体，与 ResolveAccountModelMapping（nil 账户解析不到任何行）保持一致返回
// false。跨协议映射不再按 provider/provider 档案排除 source family（供应商
// 解耦 B4 W2 拆门）：映射行 family/mode 合法性由写侧
// validateEntryMappingFamilyLinkage（§5.2 矩阵 + §5.3 mode 交集）在保存时
// 保证，运行时按账户声明放行。
func IsAdmissibleModelMapping(mapping AccountModelMapping, account *RuntimeAccount) bool {
	if account == nil {
		return false
	}
	if mapping.Enabled != nil && !*mapping.Enabled {
		return false
	}
	if !isAccountModelMappingSourceEndpointFamily(mapping.SourceEndpointFamily) {
		return false
	}
	if accountmodelMappingRewriteIsIdentity(mapping) {
		return false
	}
	return isOpenAIModelMappingRuntimeConversionSupported(&mapping, account)
}

// accountmodelMappingRewriteIsIdentity 判定映射行是否为左右恒等改写：
// exact↔exact 同名同族，或 prefix↔prefix 同前缀体同族；prefix→exact 固定
// 目标名与任何命中请求名长度不同，天然非恒等；exact→prefix 无后缀可接，
// 由 accountmodel.Resolve 与写侧拒绝，不按恒等解释。
func accountmodelMappingRewriteIsIdentity(mapping AccountModelMapping) bool {
	if mapping.SourceEndpointFamily != mapping.UpstreamEndpointFamily {
		return false
	}
	sourceMode, sourceOK := accountmodel.NormalizeMatchMode(mapping.SourceMatchMode)
	targetMode, targetOK := accountmodel.NormalizeMatchMode(mapping.UpstreamMatchMode)
	if !sourceOK || !targetOK {
		return false
	}
	if sourceMode == accountmodel.MatchModeExact && targetMode == accountmodel.MatchModeExact {
		return mapping.UpstreamModel == mapping.SourceModel
	}
	if sourceMode == accountmodel.MatchModePrefix && targetMode == accountmodel.MatchModePrefix {
		sourceBody, sourceBodyOK := accountmodel.PrefixPatternBody(mapping.SourceModel)
		targetBody, targetBodyOK := accountmodel.PrefixPatternBody(mapping.UpstreamModel)
		return sourceBodyOK && targetBodyOK && sourceBody == targetBody
	}
	return false
}

func accountMappings(account *RuntimeAccount) []AccountModelMapping {
	if account == nil {
		return nil
	}
	return account.ModelMappings
}

// IsProtocolEquivalentEndpointFamily reports whether source / target form one of
// the 10 allowed protocol-equivalent mapping pairs: the same family (含五域
// 独立域 images/embeddings/rerank，2026-11-26 入 10 pair 矩阵), or the
// Gemini native stream→generate normalization. Cross-protocol pairs (including
// the retired responses→chat_completions bridge) return false. 判定唯一函数源
// 在 accountmodel.IsProtocolEquivalentFamilyPair。
func IsProtocolEquivalentEndpointFamily(source, target string) bool {
	return accountmodel.IsProtocolEquivalentFamilyPair(source, target)
}

// isOpenAIModelMappingRuntimeConversionSupported 是 §6.2 10 pair 矩阵的运行时
// 投影：只放行协议等价映射（同族改名，或 Gemini
// stream_generate_content→generate_content 流式归一）。2026-11-07 跨协议模型
// 映射退役，OpenAI v1 Responses→Chat Completions bridge 放行一并删除；写侧
// accounts.entryMappingPairTargetModes 与本处由 golden
// （accounts/testdata/entry_mapping_pairs.json）锁定同一口径。
func isOpenAIModelMappingRuntimeConversionSupported(mapping *AccountModelMapping, account *RuntimeAccount) bool {
	return IsProtocolEquivalentEndpointFamily(mapping.SourceEndpointFamily, mapping.UpstreamEndpointFamily)
}

// NormalizeAnthropicFamily reports whether the token is the anthropic
// messages upstream family (either protocol name or the stored row token).
func NormalizeAnthropicFamily(family string) bool {
	return family == "anthropic_messages" || family == "messages"
}

// ModelMappedUpstreamPathAndQuery 保留作为 chain URL 构建器的映射改写挂钩
// （BUG-0178）。10 pair 协议等价矩阵下不再有任何需要改写上游路径的映射组合：
// 同族改名沿用客户端路径；Gemini stream 归一与原生 Code Assist 的路径/mode
// 改写由 chain_driver 的 gemini 原生分支
// （geminiGenerateContentModelMappedUpstreamPathAndQuery）承担。跨族 case
// （responses→chat_completions 的 /chat/completions 改写、anthropic/gemini
// 桥路径改写）随 2026-11-07 跨协议映射退役删除；即使上游传入退役组合，也
// 保持原路径返回 false，不再为其合成桥路径。
func ModelMappedUpstreamPathAndQuery(originalPathAndQuery string, _ *gatewayproto.ResolvedModelMapping) (string, bool) {
	return originalPathAndQuery, false
}
