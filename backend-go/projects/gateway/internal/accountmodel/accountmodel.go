// Package accountmodel 是共享 accountmodel 解析包的 gateway 兼容转发层。
//
// 唯一实现位于 shared/platform/accountmodel（支持项 + 账户模型映射的运行时
// 解析函数源）；本包只保留既有类型别名与函数转发，避免 gateway 调用点大范围
// 改 import，同时禁止在此重新实现匹配逻辑。探针/人工测试直接复用共享包。
package accountmodel

import (
	shared "github.com/huanminabc/juhe-ai/backend-go-platform/accountmodel"
)

// 支持项/映射的匹配模式词表（§5.2）。历史/缺省空值按 exact 解释。
const (
	MatchModeExact  = shared.MatchModeExact
	MatchModePrefix = shared.MatchModePrefix
)

// Resolution.MatchKind 词表：直连支持项命中，或映射命中（§6.4）。
const (
	MatchKindDirect  = shared.MatchKindDirect
	MatchKindMapping = shared.MatchKindMapping
)

// 映射源可接受协议族（§6.2 十族）。
const (
	FamilyChatCompletions       = shared.FamilyChatCompletions
	FamilyResponses             = shared.FamilyResponses
	FamilyMessages              = shared.FamilyMessages
	FamilyGenerateContent       = shared.FamilyGenerateContent
	FamilyStreamGenerateContent = shared.FamilyStreamGenerateContent
	FamilyVideoGeneration       = shared.FamilyVideoGeneration
	FamilyTts                   = shared.FamilyTts
	FamilyImages                = shared.FamilyImages
	FamilyEmbeddings            = shared.FamilyEmbeddings
	FamilyRerank                = shared.FamilyRerank
)

// ErrInvalidRequestModelName 是请求模型名校验失败的哨兵错误。
var ErrInvalidRequestModelName = shared.ErrInvalidRequestModelName

// 类型别名：保持 gateway 调用点与测试按既有字段名直接读写。
type (
	Mapping             = shared.Mapping
	Resolution          = shared.Resolution
	SupportItem         = shared.SupportItem
	AccountDeclarations = shared.AccountDeclarations
)

// NormalizeMatchMode 归一模式词表。
func NormalizeMatchMode(mode string) (string, bool) {
	return shared.NormalizeMatchMode(mode)
}

// PrefixPatternBody 拆出 prefix 模式的匹配前缀体。
func PrefixPatternBody(pattern string) (string, bool) {
	return shared.PrefixPatternBody(pattern)
}

// IsMappingSourceFamilyAllowed 报告协议族是否属于映射可接受源族集。
func IsMappingSourceFamilyAllowed(family string) bool {
	return shared.IsMappingSourceFamilyAllowed(family)
}

// IsProtocolEquivalentFamilyPair 报告源/目标协议族是否构成 §6.2 允许的 pair。
func IsProtocolEquivalentFamilyPair(source, target string) bool {
	return shared.IsProtocolEquivalentFamilyPair(source, target)
}

// IsValidOutboundName 报告名字是否可作为具体出站名发给上游。
func IsValidOutboundName(name string) bool {
	return shared.IsValidOutboundName(name)
}

// ValidateRequestModelName 校验客户端请求模型名。
func ValidateRequestModelName(name string) error {
	return shared.ValidateRequestModelName(name)
}

// Resolve 按 §6.4 账户内解析顺序判定请求名在该账户上的命中。
func Resolve(requestedModel, requestedEndpointFamily string, exactSupports []string, prefixSupports []string, mappings []Mapping) (Resolution, bool) {
	return shared.Resolve(requestedModel, requestedEndpointFamily, exactSupports, prefixSupports, mappings)
}

// ResolveMapping 只解析账户模型映射侧命中（供探针/人工测试复用）。
func ResolveMapping(requestedModel, requestedEndpointFamily string, exactSupports []string, mappings []Mapping) (Resolution, bool) {
	return shared.ResolveMapping(requestedModel, requestedEndpointFamily, exactSupports, mappings)
}

// Declares 按 §8 的“可见声明”口径判定请求名是否被该账户声明。
func Declares(requestedModel, requestedEndpointFamily string, exactSupports, prefixSupports []string, mappings []Mapping) bool {
	return shared.Declares(requestedModel, requestedEndpointFamily, exactSupports, prefixSupports, mappings)
}

// ProjectAccounts 按账户分别执行 §7.1 投影后取并集。
func ProjectAccounts(accounts []AccountDeclarations, platformCatalog []string) []string {
	return shared.ProjectAccounts(accounts, platformCatalog)
}

// ProjectDeclaredModels 计算账户声明对外的“具体名”并集。
func ProjectDeclaredModels(exactSupports []string, prefixSupports []string, mappings []Mapping, platformCatalog []string) []string {
	return shared.ProjectDeclaredModels(exactSupports, prefixSupports, mappings, platformCatalog)
}
