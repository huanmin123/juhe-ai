// Package accountmodel 是账户支持项 + 账户模型映射的唯一运行时解析函数源
// （自定义模型与模型映射设计 §5/§6.3/§6.4）。叶子包：不依赖本仓库任何其它
// 包，供 gateway 运行链路、探针/人工测试（accounttest/accountprobe）共用；
// 禁止在任何调用方复刻第二套匹配逻辑。gateway 的 internal/accountmodel 是
// 本包的兼容转发层。
//
// 数据事实（P1/P2 已落库）：
//   - account_supported_models(account_id, id, upstream_model, match_mode)：
//     exact 存具体名；prefix 存带末尾单星的完整模式（星号前至少 1 字符）。
//   - account_entry_mappings(source_match_mode, target_supported_model_id,
//     target_endpoint_family, enabled)：映射目标经复合外键锁定本账户支持项，
//     运行时读到的 TargetModel 即目标支持项的 upstream_model 原名。
package accountmodel

import (
	"errors"
	"fmt"
	"strings"
)

// 支持项/映射的匹配模式词表（§5.2）。历史/缺省空值按 exact 解释。
const (
	MatchModeExact  = "exact"
	MatchModePrefix = "prefix"
)

// Resolution.MatchKind 词表：直连支持项命中，或映射命中（§6.4）。
const (
	MatchKindDirect  = "direct"
	MatchKindMapping = "mapping"
)

// 请求/出站名的字节边界（§6.2：映射源 1..256 UTF-8 bytes；§6.3：替换产物
// 1..256 bytes）。
const requestModelMaxBytes = 256

// 映射源可接受协议族（gatewayopenai.isAccountModelMappingSourceEndpointFamily
// 同词表；六文本/媒体族 + Gemini 双族 + 五域独立域三族）。词表外的源族行
// （含非法数据写入的 count_tokens 等）一律不参与映射解析。
const (
	FamilyChatCompletions       = "chat_completions"
	FamilyResponses             = "responses"
	FamilyMessages              = "messages"
	FamilyGenerateContent       = "generate_content"
	FamilyStreamGenerateContent = "stream_generate_content"
	FamilyVideoGeneration       = "video_generation"
	FamilyTts                   = "tts"
	FamilyImages                = "images"
	FamilyEmbeddings            = "embeddings"
	FamilyRerank                = "rerank"
)

// ErrInvalidRequestModelName 是 ValidateRequestModelName 所有失败的哨兵错误：
// 入口层按 errors.Is 映射本地 400 invalid_request（§6.3/§8.2），不进入候选过滤。
var ErrInvalidRequestModelName = errors.New("invalid request model")

// Mapping 是账户模型映射行的运行时投影（account_entry_mappings + 目标支持项
// 名解析结果）。Mode 字段空值按 exact 解释。
type Mapping struct {
	SourceModel          string
	SourceMatchMode      string
	SourceEndpointFamily string
	// TargetModel 是目标支持项的 upstream_model 原名：prefix 支持项带末尾星号。
	TargetModel          string
	TargetMatchMode      string
	TargetEndpointFamily string
	Enabled              bool
}

// Resolution 是 §6.4 的一次命中产物。OutboundModel 恒为合法具体出站名
// （直连 exact = 支持项原名；直连 prefix = 请求名本身；映射 = §6.3 替换结果
// 或固定目标名），调用方不得再对它做模式解释或拼星号。
type Resolution struct {
	OutboundModel string
	// MatchKind 是 MatchKindDirect / MatchKindMapping。
	MatchKind string
	// MatchMode 是命中声明的模式：直连 = 支持项模式；映射 = 目标支持项模式。
	MatchMode string
	// MappingIndex 是命中映射行在传入切片中的下标；直连恒为 -1。
	MappingIndex int
	// SourceEndpointFamily / TargetEndpointFamily：直连两者均为请求协议族；
	// 映射为映射行两族。
	SourceEndpointFamily string
	TargetEndpointFamily string
	// SourceMatchMode / TargetMatchMode：直连两者均为支持项模式；映射为映射
	// 行两模式（归一后，空值已按 exact 填充）。
	SourceMatchMode string
	TargetMatchMode string
}

// SupportItem 是账户支持项的运行时投影（account_supported_models 行）。
type SupportItem struct {
	// Model：exact 存具体名；prefix 存带末尾单星的完整模式。
	Model     string
	MatchMode string
}

// NormalizeMatchMode 归一模式词表：空值按 exact；exact/prefix 原样；其它值
// 非法（返回第二个 false）。
func NormalizeMatchMode(mode string) (string, bool) {
	switch mode {
	case "", MatchModeExact:
		return MatchModeExact, true
	case MatchModePrefix:
		return MatchModePrefix, true
	}
	return mode, false
}

// PrefixPatternBody 拆出 prefix 模式的匹配前缀体（§5.2：末尾单个星号且星号
// 前至少一个字符；体内不得再有星号）。非 prefix 形状返回 false。
func PrefixPatternBody(pattern string) (string, bool) {
	if !strings.HasSuffix(pattern, "*") {
		return "", false
	}
	body := pattern[:len(pattern)-1]
	if body == "" || strings.Contains(body, "*") {
		return "", false
	}
	return body, true
}

// IsMappingSourceFamilyAllowed 报告协议族是否属于映射可接受源族集。
func IsMappingSourceFamilyAllowed(family string) bool {
	switch family {
	case FamilyChatCompletions, FamilyResponses, FamilyMessages,
		FamilyGenerateContent, FamilyStreamGenerateContent,
		FamilyVideoGeneration, FamilyTts,
		FamilyImages, FamilyEmbeddings, FamilyRerank:
		return true
	}
	return false
}

// IsProtocolEquivalentFamilyPair 报告源/目标协议族是否构成 §6.2 的 10 个允许
// family pair：同族（含五域独立域），或唯一跨族例外 Gemini
// stream_generate_content → generate_content 归一。其它跨族组合返回 false。
func IsProtocolEquivalentFamilyPair(source, target string) bool {
	return source == target ||
		(source == FamilyStreamGenerateContent && target == FamilyGenerateContent)
}

// outboundNameCharAllowed 判定出站名字符是否在 §5.2 白名单（ASCII 字母数字
// 与 `. _ - : / @ +`；非 ASCII 字节含全角星号、空白、控制字符一律拒绝，与
// 写侧 supported_models.go supportModelCharAllowed 同词表）。
func outboundNameCharAllowed(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	}
	switch b {
	case '.', '_', '-', ':', '/', '@', '+':
		return true
	}
	return false
}

// IsValidOutboundName 报告名字是否可作为具体出站名发给上游（§6.3）：1..256
// bytes、§5.2 白名单、无 `..` 路径段、无 `*`。
func IsValidOutboundName(name string) bool {
	return validateOutboundName(name) == nil
}

func validateOutboundName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: 出站模型名为空", ErrInvalidRequestModelName)
	}
	if len(name) > requestModelMaxBytes {
		return fmt.Errorf("%w: 出站模型名超过 %d bytes", ErrInvalidRequestModelName, requestModelMaxBytes)
	}
	if strings.Contains(name, "*") {
		return fmt.Errorf("%w: 出站模型名包含通配星号", ErrInvalidRequestModelName)
	}
	if strings.Contains(name, "..") {
		return fmt.Errorf("%w: 出站模型名包含 .. 路径段", ErrInvalidRequestModelName)
	}
	for index := 0; index < len(name); index++ {
		if !outboundNameCharAllowed(name[index]) {
			return fmt.Errorf("%w: 出站模型名包含白名单外字符（只允许字母、数字和 . _ - : / @ +）", ErrInvalidRequestModelName)
		}
	}
	return nil
}

// ValidateRequestModelName 校验客户端请求模型名（§6.3/§8.2）：去首尾空白后
// 不得为空、不得超过 256 bytes、不得含 `*`、控制字符、`..` 路径段或白名单外
// 字符。失败一律返回包装 ErrInvalidRequestModelName 的错误，入口层据此返回
// 本地 400 invalid_request。
func ValidateRequestModelName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return fmt.Errorf("%w: 请求 model 不能为空", ErrInvalidRequestModelName)
	}
	if len(trimmed) > requestModelMaxBytes {
		return fmt.Errorf("%w: 请求 model 超过 %d bytes", ErrInvalidRequestModelName, requestModelMaxBytes)
	}
	if strings.Contains(trimmed, "*") {
		return fmt.Errorf("%w: 请求 model 不允许包含通配星号", ErrInvalidRequestModelName)
	}
	if strings.Contains(trimmed, "..") {
		return fmt.Errorf("%w: 请求 model 不允许包含 .. 路径段", ErrInvalidRequestModelName)
	}
	for index := 0; index < len(trimmed); index++ {
		b := trimmed[index]
		if b < 0x20 || b == 0x7f {
			return fmt.Errorf("%w: 请求 model 不允许包含控制字符", ErrInvalidRequestModelName)
		}
		if !outboundNameCharAllowed(b) {
			return fmt.Errorf("%w: 请求 model 包含白名单外字符（只允许字母、数字和 . _ - : / @ +）", ErrInvalidRequestModelName)
		}
	}
	return nil
}

// Resolve 按 §6.4 账户内解析顺序判定请求名在该账户上的命中：
//
//  1. 请求名与某条 exact 支持项字面相等 → 直连该支持项；
//  2. 否则与某条启用 exact 映射源（源族 = 请求族）字面相等 → 命中该映射；
//  3. 否则在所有启用 prefix 支持项 / 映射源中取最长匹配前缀（后缀非空才
//     命中）；同最长前缀出现两个不同声明（只可能来自 §6.2 禁止的重叠非法
//     数据）→ 返回 false，不任选其一；
//  4. 无命中 → (zero, false)。
//
// 行有效性（不合法行跳过，不影响其它候选）：停用行、模式词表外、exact→prefix
// 映射（无后缀可接）、源族不在可接受集、源族 ≠ 请求族、family pair 越出
// §6.2 十对、左右恒等改写（同名同族，prefix 按前缀体比较）、prefix 模式语法
// 非法。出站名必须是具体名（IsValidOutboundName）；非法产物令该行/候选不合格
// 并继续扫描，绝不把非法名或模式星号发给上游。
func Resolve(requestedModel, requestedEndpointFamily string, exactSupports []string, prefixSupports []string, mappings []Mapping) (Resolution, bool) {
	requested := strings.TrimSpace(requestedModel)
	if requested == "" {
		return Resolution{}, false
	}
	// §5.3/§8：账户最终支持项必须至少含一个 exact 锚点——无 exact 支持项的
	// 账户（含只有 prefix 通配的纯通配集合）属数据异常，不参与解析、不产出
	// 候选（守卫唯一落点在本函数，调用方不再各自复刻）。
	if len(exactSupports) == 0 {
		return Resolution{}, false
	}

	// 1. exact 支持项直连（字面相等，不做大小写折叠）。
	for _, item := range exactSupports {
		if item != requested {
			continue
		}
		if !IsValidOutboundName(requested) {
			continue
		}
		return Resolution{
			OutboundModel:        requested,
			MatchKind:            MatchKindDirect,
			MatchMode:            MatchModeExact,
			MappingIndex:         -1,
			SourceEndpointFamily: requestedEndpointFamily,
			TargetEndpointFamily: requestedEndpointFamily,
			SourceMatchMode:      MatchModeExact,
			TargetMatchMode:      MatchModeExact,
		}, true
	}

	// 2/3. 映射侧 exact / 最长 prefix（与 prefix 支持项同场竞争）。
	scan := scanMappings(requested, requestedEndpointFamily, mappings)
	if scan.Found && scan.MatchMode == MatchModeExact {
		return scan.Resolution, true
	}

	// 3. 最长前缀：prefix 支持项与启用 prefix 映射源同场竞争；同长度即同
	//    前缀体，两个声明并存属非法重叠数据 → 返回 false。
	bestLength := -1
	var best Resolution
	found := false
	for _, pattern := range prefixSupports {
		body, ok := PrefixPatternBody(pattern)
		if !ok {
			continue
		}
		if !prefixHit(requested, body) {
			continue
		}
		if !IsValidOutboundName(requested) {
			continue
		}
		if found && bestLength == len(body) {
			// 同最长前缀歧义：直连声明与映射声明（或两条非法并存的支持项）
			// 同体命中同一请求，拒绝任选。
			return Resolution{}, false
		}
		if !found || len(body) > bestLength {
			found = true
			bestLength = len(body)
			best = Resolution{
				OutboundModel:        requested,
				MatchKind:            MatchKindDirect,
				MatchMode:            MatchModePrefix,
				MappingIndex:         -1,
				SourceEndpointFamily: requestedEndpointFamily,
				TargetEndpointFamily: requestedEndpointFamily,
				SourceMatchMode:      MatchModePrefix,
				TargetMatchMode:      MatchModePrefix,
			}
		}
	}
	if scan.Found {
		if found && bestLength == scan.PrefixLength {
			return Resolution{}, false
		}
		if !found || scan.PrefixLength > bestLength {
			if scan.Ambiguous {
				return Resolution{}, false
			}
			return scan.Resolution, true
		}
	}
	if found {
		return best, true
	}

	// 4. 无命中。
	return Resolution{}, false
}

// mappingScan 是映射侧扫描结果：MatchMode 为 exact 时可直接返回；为 prefix
// 时 PrefixLength 供 Resolve 与 prefix 支持项比较最长前缀。Ambiguous 表示
// 存在两个不同映射声明命中同一最长前缀（§6.2 禁止的重叠非法数据），调用方
// 只有在它确实是最长命中时才必须整体拒绝；更长的支持项仍可胜出。
type mappingScan struct {
	Resolution   Resolution
	MatchMode    string
	PrefixLength int
	Found        bool
	Ambiguous    bool
}

// scanMappings 在同一遍扫描中实现映射侧 exact 优先与最长 prefix 选择，供
// Resolve（支持项 + 映射同场）与 ResolveMapping（仅映射，探针/人工测试）共用。
// 同长度 prefix 出现两个可准入映射声明时标记 Ambiguous，但继续寻找更长前缀；
// 调用方按最终最长命中决定是否拒绝，避免较短非法重复行遮蔽更长的合法声明。
func scanMappings(requested, requestedEndpointFamily string, mappings []Mapping) mappingScan {
	// 1. 启用 exact 映射源字面相等（源族 = 请求族；精确→通配拒绝）。
	for index := range mappings {
		mapping := &mappings[index]
		if !mappingRowAdmissible(mapping, requestedEndpointFamily) {
			continue
		}
		sourceMode, _ := NormalizeMatchMode(mapping.SourceMatchMode)
		if sourceMode != MatchModeExact || mapping.SourceModel != requested {
			continue
		}
		targetMode, _ := NormalizeMatchMode(mapping.TargetMatchMode)
		if targetMode != MatchModeExact {
			continue
		}
		resolution, ok := mappingResolution(mapping, index, requested, targetMode, "")
		if !ok {
			continue
		}
		return mappingScan{Resolution: resolution, MatchMode: MatchModeExact, Found: true}
	}

	// 2. 启用 prefix 映射源最长前缀；同长度命中标记歧义但继续寻找更长前缀。
	bestLength := -1
	var best mappingScan
	found := false
	for index := range mappings {
		mapping := &mappings[index]
		if !mappingRowAdmissible(mapping, requestedEndpointFamily) {
			continue
		}
		sourceMode, _ := NormalizeMatchMode(mapping.SourceMatchMode)
		if sourceMode != MatchModePrefix {
			continue
		}
		body, ok := PrefixPatternBody(mapping.SourceModel)
		if !ok || !prefixHit(requested, body) {
			continue
		}
		targetMode, _ := NormalizeMatchMode(mapping.TargetMatchMode)
		suffix := requested[len(body):]
		resolution, ok := mappingResolution(mapping, index, requested, targetMode, suffix)
		if !ok {
			continue
		}
		if found && bestLength == len(body) {
			best.Ambiguous = true
			continue
		}
		if !found || len(body) > bestLength {
			found = true
			bestLength = len(body)
			best = mappingScan{
				Resolution:   resolution,
				MatchMode:    MatchModePrefix,
				PrefixLength: len(body),
				Found:        true,
			}
		}
	}
	if found {
		return best
	}
	return mappingScan{}
}

// ResolveMapping 只解析账户模型映射侧命中，不参与 exact 支持项直连与 prefix
// 支持项竞争；供探针/人工测试复用与 Resolve 完全相同的映射规则。与 Resolve
// 一样先执行 exact 锚点守卫（§5.3/§8）：无 exact 支持项的异常账户不参与映射，
// 避免探针/人工测试与网关运行时对同一账户给出不同出站模型。
// 调用方应只传入启用行（或把 Mapping.Enabled 置 true；本函数仍按行准入过滤）。
// 返回 false 表示本次请求没有可应用的映射，调用方保持请求原名。
func ResolveMapping(requestedModel, requestedEndpointFamily string, exactSupports []string, mappings []Mapping) (Resolution, bool) {
	requested := strings.TrimSpace(requestedModel)
	family := strings.TrimSpace(requestedEndpointFamily)
	if requested == "" || family == "" || len(exactSupports) == 0 {
		return Resolution{}, false
	}
	scan := scanMappings(requested, family, mappings)
	if !scan.Found || scan.Ambiguous {
		return Resolution{}, false
	}
	return scan.Resolution, true
}

// prefixHit 报告请求名是否命中前缀体：以 body 开头且存在非空后缀（§5.2/§6.3
// 空后缀不命中）。字面比较，不经过 LIKE/通配，`%`/`_` 等字符无特殊含义。
func prefixHit(requested, body string) bool {
	return strings.HasPrefix(requested, body) && len(requested) > len(body)
}

// Declares 按 §8 的“可见声明”口径判定请求名是否被该账户声明（区别于
// Resolve 的可执行语义）：支持项按 exact 字面 / prefix 前缀命中；映射只看
// enabled + 源族等于请求族 + 源名字 exact / prefix 命中。**不校验**目标可
// 解析性、出站名合法性、family pair、恒等、连接或能力域——这些归候选硬
// 过滤：声明命中但硬过滤无候选应表现为 503，而不是 404（§8 错误语义）。
// 停用映射不构成声明；另一源族的映射不构成声明；请求名为空不构成声明。
func Declares(requestedModel, requestedEndpointFamily string, exactSupports, prefixSupports []string, mappings []Mapping) bool {
	requested := strings.TrimSpace(requestedModel)
	if requested == "" {
		return false
	}
	// 与 Resolve 同源的 exact 锚点守卫（§5.3/§8）：无 exact 支持项的纯通配
	// 账户是数据异常，对任何请求名都不构成声明。
	if len(exactSupports) == 0 {
		return false
	}
	for _, item := range exactSupports {
		if item == requested {
			return true
		}
	}
	for _, pattern := range prefixSupports {
		if body, ok := PrefixPatternBody(pattern); ok && prefixHit(requested, body) {
			return true
		}
	}
	for index := range mappings {
		mapping := &mappings[index]
		// §8「不可映射族只由支持项声明」：源族不在可接受集（count_tokens 等）
		// 的映射行即使与请求族相等也不构成声明。
		if !mapping.Enabled || !IsMappingSourceFamilyAllowed(mapping.SourceEndpointFamily) || mapping.SourceEndpointFamily != requestedEndpointFamily {
			continue
		}
		sourceMode, ok := NormalizeMatchMode(mapping.SourceMatchMode)
		if !ok {
			continue
		}
		if sourceMode == MatchModeExact {
			if mapping.SourceModel == requested {
				return true
			}
			continue
		}
		if body, ok := PrefixPatternBody(mapping.SourceModel); ok && prefixHit(requested, body) {
			return true
		}
	}
	return false
}

// mappingRowAdmissible 判定映射行的族侧有效性：启用 + 源族在可接受集 +
// 源族等于请求族 + family pair 属 §6.2 十对 + 非左右恒等改写（恒等包括
// exact↔exact 同名同族与 prefix↔prefix 同前缀体同族；prefix→exact 固定目标
// 名与任何命中请求名长度不同，天然非恒等；exact→prefix 在调用点先行拒绝）。
func mappingRowAdmissible(mapping *Mapping, requestedEndpointFamily string) bool {
	if !mapping.Enabled {
		return false
	}
	if _, ok := NormalizeMatchMode(mapping.SourceMatchMode); !ok {
		return false
	}
	if _, ok := NormalizeMatchMode(mapping.TargetMatchMode); !ok {
		return false
	}
	if !IsMappingSourceFamilyAllowed(mapping.SourceEndpointFamily) {
		return false
	}
	if mapping.SourceEndpointFamily != requestedEndpointFamily {
		return false
	}
	if !IsProtocolEquivalentFamilyPair(mapping.SourceEndpointFamily, mapping.TargetEndpointFamily) {
		return false
	}
	return !mappingRewriteIsIdentity(mapping)
}

// mappingRewriteIsIdentity 判定映射是否为左右恒等改写（恒等拒绝语义与
// gatewayopenai.IsAdmissibleModelMapping 同源口径，prefix 行按前缀体比较）。
func mappingRewriteIsIdentity(mapping *Mapping) bool {
	if mapping.SourceEndpointFamily != mapping.TargetEndpointFamily {
		return false
	}
	sourceMode, _ := NormalizeMatchMode(mapping.SourceMatchMode)
	targetMode, _ := NormalizeMatchMode(mapping.TargetMatchMode)
	if sourceMode == MatchModeExact && targetMode == MatchModeExact {
		return mapping.SourceModel == mapping.TargetModel
	}
	if sourceMode == MatchModePrefix && targetMode == MatchModePrefix {
		sourceBody, sourceOk := PrefixPatternBody(mapping.SourceModel)
		targetBody, targetOk := PrefixPatternBody(mapping.TargetModel)
		return sourceOk && targetOk && sourceBody == targetBody
	}
	return false
}

// mappingResolution 按 §6.3 计算映射命中的出站名：源 prefix 时非空后缀拼到
// 目标 prefix 体（目标 exact 时固定目标名，不拼后缀）；产物必须是具体合法名。
func mappingResolution(mapping *Mapping, index int, requested string, targetMode string, suffix string) (Resolution, bool) {
	outbound := ""
	switch targetMode {
	case MatchModeExact:
		outbound = mapping.TargetModel
	case MatchModePrefix:
		targetBody, ok := PrefixPatternBody(mapping.TargetModel)
		if !ok {
			return Resolution{}, false
		}
		outbound = targetBody + suffix
	default:
		return Resolution{}, false
	}
	if !IsValidOutboundName(outbound) {
		return Resolution{}, false
	}
	sourceMode, _ := NormalizeMatchMode(mapping.SourceMatchMode)
	return Resolution{
		OutboundModel:        outbound,
		MatchKind:            MatchKindMapping,
		MatchMode:            targetMode,
		MappingIndex:         index,
		SourceEndpointFamily: mapping.SourceEndpointFamily,
		TargetEndpointFamily: mapping.TargetEndpointFamily,
		SourceMatchMode:      sourceMode,
		TargetMatchMode:      targetMode,
	}, true
}
