package accounts

// 账户支持项 / 账号模型映射 / 检查模型 写路径核心（自定义模型与模型映射设计
// §5/§6/§11，v27 目标形态）。本文件的 syncAccountSupportedItems /
// syncAccountEntryMappings 是 account_supported_models（upstream_model +
// match_mode 新形状）与 account_entry_mappings（target_supported_model_id +
// source_match_mode）删除/替换的唯一写入口，四个调用方各自负责检查模型引用的
// 解除与回填（§5.4）：create（创建事务序 NULL→同步→回填）、patch（编辑收缩臂
// 引用先解除）、batch（apply 段引用先解除，prepare 段保证换名）、jobs 清理
// （物理删除账户前先置空引用）；health_check_supported_model_id 的直写点也在
// 各调用方（patch 收缩臂/batch 回填/jobs 清理置空），不在本文件。
//
// 契约要点（设计原文为准，此处只列实现锚点）：
//   - 支持项只保存上游原名 + 匹配模式；名字白名单 字母数字 `. _ - : / @ +`，
//     prefix 先去末尾单星再校验；单项 1..200 UTF-8 bytes、每账户 ≤64；
//     最终集合非空且至少一个 exact（纯通配拒绝）。
//   - 映射源 1..256 bytes；自然键 (account_id, source_model,
//     source_endpoint_family)；目标必须属于本账户最终支持项（按名字解析
//     target_supported_model_id）；映射源与本账户任一支持项同名/通配重叠 →
//     409 account_public_model_conflict；精确→通配、左右恒等拒绝；映射源之间
//     允许前缀嵌套。
//   - family pair 白名单 10 个（§6.2）：六个文本/媒体同族 + Gemini
//     stream_generate_content→generate_content 归一 + images/embeddings/rerank
//     同族。文本族要求目标连接启用目标 family 对应 endpoint mode；五域要求
//     账户 capability_domain 等于目标 family 对应域、目标连接 enabled、目标
//     支持项存在（不要求 mode）。
//   - 检查模型是支持项引用（health_check_supported_model_id），必须是最终集合
//     中 match_mode=exact 的项；创建未提交时按 registry vendor × domain
//     默认 exact 具体名优先、再退首个 exact 派生（§11.5）；授权实例恒 NULL
//     （运行态读来源账户）。
//   - 目录不是门禁（§3）：支持项/映射/检查模型不要求 models 目录存在、active
//     或有价；旧目录断言已随 P2b2 拆除（accountstransfer 校验统一走本文件
//     的 buildSupportModelSet / validateAndResolveModelMappings 事务内路径）。
//
// 事务序（§5.4 延迟约束触发器契约）：INSERT accounts（检查模型 NULL）→ 同步
// 支持项 → 回填 health_check_supported_model_id → 同步映射 → 提交；提交时
// accounts_health_check_supported_model_guard 断言资源账户非 NULL、授权实例 NULL。

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// ---- 上限（§5.2）----

const (
	// supportModelMaxBytes 是支持项单项上限（prefix 含末尾星号计入）。
	supportModelMaxBytes = 200
	// mappingSourceMaxBytes 是映射源上限（§6.2：1..256 UTF-8 bytes）。
	mappingSourceMaxBytes = 256
	// maxSupportedModelsPerAccount 是每账户支持项上限。
	maxSupportedModelsPerAccount = 64
)

// support model match modes（accountscore 枚举的包内别名）。
const (
	supportMatchModeExact  = accountscore.SupportMatchModeExact
	supportMatchModePrefix = accountscore.SupportMatchModePrefix
)

// conflict codes（错误码风格对齐既有 account_* 词表）。
const (
	codeAccountPublicModelConflict = accountscore.CodeAccountPublicModelConflict
	codeSupportItemInUse           = accountscore.CodeSupportItemInUse
)

// ---- 名字与模式语法（§5.2）----

// supportModelCharAllowed 判定名字字符是否在白名单（字母数字 `. _ - : / @ +`）。
// 非 ASCII 字节（含全角星号、空白、控制字符）一律不在白名单。
func supportModelCharAllowed(b byte) bool {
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

// validateSupportModelBody 校验去掉模式星号后的名字正文：白名单、无 `..`、
// 非空、≤maxBytes（正文校验不含末尾星号；prefix 的完整模式上限由调用方计入）。
func validateSupportModelBody(body string, maxBytes int, label string) error {
	if body == "" {
		return &ValidationError{Message: label + "不能为空"}
	}
	if len(body) > maxBytes {
		return &ValidationError{Message: fmt.Sprintf("%s长度不能超过 %d 字符", label, maxBytes)}
	}
	if strings.Contains(body, "..") {
		return &ValidationError{Message: fmt.Sprintf("%s不能包含 .. 路径段：%s", label, body)}
	}
	for index := 0; index < len(body); index++ {
		if !supportModelCharAllowed(body[index]) {
			return &ValidationError{Message: fmt.Sprintf("%s包含不允许的字符（只允许字母、数字和 . _ - : / @ +）：%s", label, body)}
		}
	}
	return nil
}

// validateSupportModelSyntax 校验一个支持项名字 + 模式（§5.2）：exact 不得含
// 星号；prefix 必须末尾单星且星号前至少一个字符；prefix 完整模式（含星号）计入
// 200 bytes。
func validateSupportModelSyntax(model, matchMode string) error {
	switch matchMode {
	case supportMatchModeExact:
		if strings.Contains(model, "*") {
			return &ValidationError{Message: fmt.Sprintf("支持模型 %s 为精确匹配，不允许包含通配星号", model)}
		}
		return validateSupportModelBody(model, supportModelMaxBytes, "支持模型")
	case supportMatchModePrefix:
		if !strings.HasSuffix(model, "*") {
			return &ValidationError{Message: fmt.Sprintf("支持模型 %s 为前缀匹配，必须以单个末尾星号结尾", model)}
		}
		body := model[:len(model)-1]
		if body == "" {
			return &ValidationError{Message: "支持模型前缀模式不能是裸星号，星号前必须至少一个字符"}
		}
		if strings.Contains(body, "*") {
			return &ValidationError{Message: fmt.Sprintf("支持模型 %s 只允许末尾单个通配星号", model)}
		}
		if len(model) > supportModelMaxBytes {
			return &ValidationError{Message: fmt.Sprintf("支持模型长度不能超过 %d 字符：%s", supportModelMaxBytes, model)}
		}
		return validateSupportModelBody(body, supportModelMaxBytes, "支持模型")
	default:
		return &ValidationError{Message: fmt.Sprintf("支持模型 %s 匹配模式无效，只允许 exact 或 prefix", model)}
	}
}

// validateMappingSourceSyntax 校验映射源（§6.2：1..256 bytes，模式语法同 §5.2）。
func validateMappingSourceSyntax(source, matchMode string) error {
	switch matchMode {
	case supportMatchModeExact, "":
		if strings.Contains(source, "*") {
			return &ValidationError{Message: fmt.Sprintf("模型映射源 %s 为精确匹配，不允许包含通配星号", source)}
		}
		return validateSupportModelBody(source, mappingSourceMaxBytes, "模型映射源")
	case supportMatchModePrefix:
		if !strings.HasSuffix(source, "*") {
			return &ValidationError{Message: fmt.Sprintf("模型映射源 %s 为前缀匹配，必须以单个末尾星号结尾", source)}
		}
		body := source[:len(source)-1]
		if body == "" {
			return &ValidationError{Message: "模型映射源前缀模式不能是裸星号，星号前必须至少一个字符"}
		}
		if strings.Contains(body, "*") {
			return &ValidationError{Message: fmt.Sprintf("模型映射源 %s 只允许末尾单个通配星号", source)}
		}
		if len(source) > mappingSourceMaxBytes {
			return &ValidationError{Message: fmt.Sprintf("模型映射源长度不能超过 %d 字符：%s", mappingSourceMaxBytes, source)}
		}
		return validateSupportModelBody(body, mappingSourceMaxBytes, "模型映射源")
	default:
		return &ValidationError{Message: fmt.Sprintf("模型映射源 %s 匹配模式无效，只允许 exact 或 prefix", source)}
	}
}

// prefixBody 返回 prefix 模式的前缀正文；exact 返回原名。
func prefixBody(matchMode, name string) string {
	if matchMode == supportMatchModePrefix && strings.HasSuffix(name, "*") {
		return name[:len(name)-1]
	}
	return name
}

// supportNamesOverlap 是 §6.2 的通配重叠判定（精确↔精确、精确↔通配、通配↔
// 精确、通配↔通配）；精确↔通配要求非空后缀（len >），两个通配模式前缀相等
// 仍属重叠。
func supportNamesOverlap(aMode, aName, bMode, bName string) bool {
	aIsPrefix := aMode == supportMatchModePrefix
	bIsPrefix := bMode == supportMatchModePrefix
	switch {
	case !aIsPrefix && !bIsPrefix:
		return aName == bName
	case !aIsPrefix && bIsPrefix:
		return strings.HasPrefix(aName, prefixBody(bMode, bName)) && len(aName) > len(prefixBody(bMode, bName))
	case aIsPrefix && !bIsPrefix:
		return strings.HasPrefix(bName, prefixBody(aMode, aName)) && len(bName) > len(prefixBody(aMode, aName))
	default:
		aPrefix := prefixBody(aMode, aName)
		bPrefix := prefixBody(bMode, bName)
		return strings.HasPrefix(aPrefix, bPrefix) || strings.HasPrefix(bPrefix, aPrefix)
	}
}

// ---- 支持项集合（§5.2/§5.3/§11.2）----

// normalizeSupportedModelItemsInput 解析管理 API supportedModels 载荷（对象数组
// {model, matchMode}，matchMode 缺省 exact）。v2 目标契约只接受对象数组，字符串
// 项与字符串数组不再兼容（导入 v1 的字符串支持项由 accountstransfer 自有版本
// 分支解析，不经过本函数）。只做 trim/形状/去重（按原始大小写），语法与集合约束
// 由 buildSupportModelSet 承载。
func normalizeSupportedModelItemsInput(value any) ([]accountscore.SupportedModelInput, error) {
	typed, ok := value.([]any)
	if !ok {
		return nil, &ValidationError{Message: "账户支持模型必须是 { model, matchMode } 对象数组"}
	}
	items := make([]accountscore.SupportedModelInput, 0, len(typed))
	for _, element := range typed {
		object, ok := element.(map[string]any)
		if !ok {
			return nil, &ValidationError{Message: "账户支持模型必须是 { model, matchMode } 对象数组"}
		}
		model := strings.TrimSpace(textString(object["model"]))
		matchMode := strings.TrimSpace(textString(object["matchMode"]))
		if matchMode == "" {
			matchMode = supportMatchModeExact
		}
		for key := range object {
			switch key {
			case "model", "matchMode":
			default:
				return nil, &ValidationError{Message: "账户支持模型条目只允许 model 与 matchMode 字段"}
			}
		}
		if model == "" {
			return nil, &ValidationError{Message: "账户支持模型条目缺少 model"}
		}
		items = append(items, accountscore.SupportedModelInput{Model: model, MatchMode: matchMode})
	}
	return items, nil
}

// buildSupportModelSet 归一并校验最终支持项集合：语法（§5.2）、同名不同模式
// 冲突（409）、同模式重复去重（按原始大小写）、数量上限、非空与 exact 锚点
// （§5.3：纯通配集合拒绝）。
func buildSupportModelSet(items []accountscore.SupportedModelInput) ([]accountscore.SupportedModelInput, error) {
	set := make([]accountscore.SupportedModelInput, 0, len(items))
	seenNames := map[string]string{} // name -> matchMode
	for _, item := range items {
		model := strings.TrimSpace(item.Model)
		matchMode := strings.TrimSpace(item.MatchMode)
		if matchMode == "" {
			matchMode = supportMatchModeExact
		}
		if err := validateSupportModelSyntax(model, matchMode); err != nil {
			return nil, err
		}
		if previous, exists := seenNames[model]; exists {
			if previous == matchMode {
				continue
			}
			return nil, &ValidationError{Code: codeAccountPublicModelConflict, Message: fmt.Sprintf("支持模型 %s 不能同时以 exact 与 prefix 两种模式提交，同一账户同一上游原名只能有一条声明", model)}
		}
		seenNames[model] = matchMode
		set = append(set, accountscore.SupportedModelInput{Model: model, MatchMode: matchMode})
	}
	if len(set) == 0 {
		return nil, &ValidationError{Message: "账户支持模型不能为空，请至少提交一个该账户支持的上游模型"}
	}
	if len(set) > maxSupportedModelsPerAccount {
		return nil, &ValidationError{Message: fmt.Sprintf("单个账户最多配置 %d 个支持模型", maxSupportedModelsPerAccount)}
	}
	hasExact := false
	for _, item := range set {
		if item.MatchMode == supportMatchModeExact {
			hasExact = true
			break
		}
	}
	if !hasExact {
		return nil, &ValidationError{Message: "账户支持模型必须至少包含一个精确（exact）模型作为检查模型锚点，纯通配集合不允许保存"}
	}
	return set, nil
}

// firstExactSupportModel 返回集合中首个 exact 项名字（检查模型派生的末端
// 回退；registry 默认具体名优先由 registryDefaultHealthCheckModel 承载）。
func firstExactSupportModel(items []accountscore.SupportedModelInput) string {
	for _, item := range items {
		if item.MatchMode == supportMatchModeExact {
			return item.Model
		}
	}
	return ""
}

// registryDefaultHealthCheckModel 是检查模型缺省派生（自定义模型与模型映射
// 设计 §11.5）：registry vendor × domain 默认 exact 具体名优先——取默认
// 名单与最终集合 exact 项的交集中第一个 registry 顺序命中；无 registry 默认
// 或交集为空时退首个 exact 项；集合无 exact 返回空串（调用方按锚点缺失
// 拒绝）。registry 无默认检查模型条目，派生只吃 exact 具体名交集。
func registryDefaultHealthCheckModel(vendorCode, domain string, items []accountscore.SupportedModelInput) string {
	if names, ok := contracts.ConnectorDefaultExactModelNames(vendorCode, domain); ok {
		exactNames := map[string]bool{}
		for _, item := range items {
			if item.MatchMode == supportMatchModeExact {
				exactNames[item.Model] = true
			}
		}
		for _, name := range names {
			if exactNames[name] {
				return name
			}
		}
	}
	return firstExactSupportModel(items)
}

// assertDraftMappingTargetsInSupportedModels 是测试派发草稿的映射目标预校验
// （v27）：映射目标支持项名字（TargetSupportedModel，旧字段兜底）必须属于
// 草稿支持模型集合。管理面/批量/导入的完整映射校验收敛到
// validateAndResolveModelMappings（P2b2）；本预校验只挡「草稿目标不在草稿
// 集合」的明显笔误，矩阵/遮蔽校验由执行链事务内承载。
func assertDraftMappingTargetsInSupportedModels(mappings []accountscore.ModelMapping, supportedModels []string) error {
	supported := map[string]bool{}
	for _, model := range supportedModels {
		trimmed := strings.TrimSpace(model)
		if trimmed != "" {
			supported[trimmed] = true
		}
	}
	if len(supported) == 0 || len(mappings) == 0 {
		return nil
	}
	invalid := []string{}
	for _, mapping := range mappings {
		target := strings.TrimSpace(mapping.TargetSupportedModel)
		if target == "" {
			target = strings.TrimSpace(mapping.UpstreamModel)
		}
		if !supported[target] {
			invalid = append(invalid, target)
		}
	}
	if len(invalid) > 0 {
		limit := accountscore.MinInt(5, len(invalid))
		return &ValidationError{Message: "映射上游模型只能选择账户支持模型：" + strings.Join(invalid[:limit], "、")}
	}
	return nil
}

// pickRegistryDefaultExactModel 是调用方已持有 registry 默认 exact 名单时的
// 派生变体（公开 API 更新面把名单随 PatchInput 传入，§11.5）：名单与最终集合
// exact 项的交集按名单顺序取首个命中，无交集退首个 exact 项。
func pickRegistryDefaultExactModel(defaults []string, items []accountscore.SupportedModelInput) string {
	if len(defaults) > 0 {
		exactNames := map[string]bool{}
		for _, item := range items {
			if item.MatchMode == supportMatchModeExact {
				exactNames[item.Model] = true
			}
		}
		for _, name := range defaults {
			if exactNames[name] {
				return name
			}
		}
	}
	return firstExactSupportModel(items)
}

// resolveHealthCheckSupportModelName 校验显式提交的检查模型（设计 §5.4）：必须是
// 最终集合中 match_mode=exact 的支持项名字，禁止通配、禁止悬空。
func resolveHealthCheckSupportModelName(submitted string, items []accountscore.SupportedModelInput) (string, error) {
	model := strings.TrimSpace(submitted)
	if model == "" {
		return "", &ValidationError{Message: "账户检查模型不能为空"}
	}
	for _, item := range items {
		if item.MatchMode == supportMatchModeExact && item.Model == model {
			return model, nil
		}
	}
	return "", &ValidationError{Message: fmt.Sprintf("账户检查模型 %s 必须是本账户 match_mode=exact 的支持模型（禁止通配项与集合外名字）", model)}
}

// supportModelSetNames 提取集合名字列表（变更披露用）。
func supportModelSetNames(items []accountscore.SupportedModelInput) []string {
	names := make([]string, 0, len(items))
	for _, item := range items {
		names = append(names, item.Model)
	}
	return names
}

// supportModelItemsEqual 判定两个支持项集合是否等价（无序、按名字+模式）。
func supportModelItemsEqual(left, right []accountscore.SupportedModelInput) bool {
	if len(left) != len(right) {
		return false
	}
	seen := map[accountscore.SupportedModelInput]int{}
	for _, item := range left {
		seen[item]++
	}
	for _, item := range right {
		if seen[item] == 0 {
			return false
		}
		seen[item]--
	}
	return true
}

// patchModelMappingsEqual 是 PATCH diff 的映射集合等价判定：无序、按归一化
// 后的 canonical 五元组（source_model、source_match_mode、source_endpoint_family、
// target_supported_model、target_endpoint_family）+ enabled 比较。accountstransfer
// 的 ModelMappingsEqual 不含 source_match_mode（旧字段形状），不再用于管理面
// diff（accountstransfer 自身消费保持不动，P2b2 迁移）。
func patchModelMappingsEqual(left, right []accountscore.ModelMapping) bool {
	keys := func(mappings []accountscore.ModelMapping) []string {
		out := make([]string, 0, len(mappings))
		for _, mapping := range mappings {
			normalized := normalizeModelMappingForWrite(mapping)
			enabled := "1"
			if normalized.Enabled != nil && !*normalized.Enabled {
				enabled = "0"
			}
			out = append(out, strings.Join([]string{
				normalized.SourceModel, normalized.SourceMatchMode,
				normalized.SourceEndpointFamily, normalized.TargetSupportedModel,
				normalized.TargetEndpointFamily, enabled,
			}, "\x00"))
		}
		sort.Strings(out)
		return out
	}
	leftKeys, rightKeys := keys(left), keys(right)
	if len(leftKeys) != len(rightKeys) {
		return false
	}
	for index := range leftKeys {
		if leftKeys[index] != rightKeys[index] {
			return false
		}
	}
	return true
}

// ---- 映射（§6）----

// normalizeModelMappingForWrite 把一条映射输入归一为写形态：新字段优先
// （TargetSupportedModel / TargetEndpointFamily / SourceMatchMode），旧字段兜底
// 镜像（accountstransfer 导入/批量 P2b2 迁移前仍写 Upstream* 两字段），并把
// 镜像回填到旧字段保证 in-package 消费者与审计载荷读到一致值。
func normalizeModelMappingForWrite(mapping accountscore.ModelMapping) accountscore.ModelMapping {
	out := mapping
	out.SourceModel = strings.TrimSpace(mapping.SourceModel)
	out.SourceMatchMode = strings.TrimSpace(mapping.SourceMatchMode)
	if out.SourceMatchMode == "" {
		out.SourceMatchMode = supportMatchModeExact
	}
	out.TargetSupportedModel = strings.TrimSpace(mapping.TargetSupportedModel)
	out.TargetEndpointFamily = strings.TrimSpace(mapping.TargetEndpointFamily)
	if out.TargetSupportedModel == "" {
		out.TargetSupportedModel = strings.TrimSpace(mapping.UpstreamModel)
	}
	if out.TargetEndpointFamily == "" {
		out.TargetEndpointFamily = strings.TrimSpace(mapping.UpstreamEndpointFamily)
	}
	// 镜像回填（旧字段消费者与 diff/审计展示一致性）。
	out.UpstreamModel = out.TargetSupportedModel
	out.UpstreamEndpointFamily = out.TargetEndpointFamily
	return out
}

// resolvedMappingWrite 是一条校验通过的映射写入事实：targetName 已确认属于
// 本事务最终支持项集合，ID 在写入口按 (账户, 名字) 解析。
type resolvedMappingWrite struct {
	source          string
	sourceMatchMode string
	sourceFamily    string
	targetName      string
	targetFamily    string
	enabled         bool
}

// mappingFamilyCapabilityDomain 返回映射目标 family 对应的能力域（§6.2：五域
// 账户 capability_domain 必须等于目标 family 对应域）。
func mappingFamilyCapabilityDomain(family string) string {
	switch family {
	case "video_generation":
		return accountscore.CapabilityDomainVideo
	case "tts":
		return accountscore.CapabilityDomainAudio
	case "images":
		return accountscore.CapabilityDomainImage
	case "embeddings":
		return accountscore.CapabilityDomainEmbedding
	case "rerank":
		return accountscore.CapabilityDomainRerank
	default:
		return accountscore.CapabilityDomainChat
	}
}

// isMediaMappingFamilySource 报告源 family 是否五域媒体族（mode 门不适用，
// capability_domain 门适用）。
func isMediaMappingFamilySource(family string) bool {
	return mappingFamilyCapabilityDomain(family) != accountscore.CapabilityDomainChat
}

// validateAndResolveModelMappings 校验映射集合（§6.2/§11.6）并解析目标支持项 ID：
//   - 源语法/模式（1..256 bytes，§5.2 词表）；
//   - family 枚举 + 10 pair 矩阵（文本族要求目标连接启用对应 mode；五域要求
//     账户 capability_domain 等于目标域）；
//   - 目标必须属于 items（按名字解析 ID，400 点名）；
//   - 组合矩阵（精确→通配拒绝、左右恒等拒绝）；
//   - 源与本账户任一支持项同名/通配重叠 → 409 account_public_model_conflict；
//   - 自然键 (source_model, source_endpoint_family) 集合内唯一（完全相同条目
//     幂等去重，冲突条目 400）。
//
// connectionModes 是账户唯一启用连接的 endpoint modes（文本族 mode 门输入）。
func validateAndResolveModelMappings(mappings []accountscore.ModelMapping, items []accountscore.SupportedModelInput, capabilityDomain string, connectionModes []string) ([]resolvedMappingWrite, error) {
	itemByName := map[string]accountscore.SupportedModelInput{}
	for _, item := range items {
		itemByName[item.Model] = item
	}
	resolved := make([]resolvedMappingWrite, 0, len(mappings))
	seenKeys := map[string]resolvedMappingWrite{}
	for _, raw := range mappings {
		mapping := normalizeModelMappingForWrite(raw)
		if err := validateMappingSourceSyntax(mapping.SourceModel, mapping.SourceMatchMode); err != nil {
			return nil, err
		}
		if !accountSourceEndpointFamilies[mapping.SourceEndpointFamily] {
			return nil, &ValidationError{Message: fmt.Sprintf("模型映射源协议族无效：%s", mapping.SourceEndpointFamily)}
		}
		if !accountUpstreamEndpointFamilies[mapping.TargetEndpointFamily] {
			return nil, &ValidationError{Message: fmt.Sprintf("模型映射目标协议族无效：%s", mapping.TargetEndpointFamily)}
		}
		// 10 pair 矩阵 + 文本族目标连接 mode 门（§6.2）。
		if err := validateEntryMappingFamilyLinkage(mapping.SourceEndpointFamily, mapping.TargetEndpointFamily, connectionModes); err != nil {
			return nil, err
		}
		// 五域：账户 capability_domain 必须等于目标 family 对应域。
		if isMediaMappingFamilySource(mapping.SourceEndpointFamily) &&
			capabilityDomain != mappingFamilyCapabilityDomain(mapping.SourceEndpointFamily) {
			return nil, &ValidationError{Message: fmt.Sprintf("模型映射目标协议族 %s 要求账户能力域为 %s，当前账户能力域为 %s",
				mapping.SourceEndpointFamily, mappingFamilyCapabilityDomain(mapping.SourceEndpointFamily), capabilityDomain)}
		}
		// 目标支持项必须属于本账户最终支持项（按名字解析，§11.2）。
		target, ok := itemByName[mapping.TargetSupportedModel]
		if !ok {
			return nil, &ValidationError{Message: fmt.Sprintf("模型映射目标 %s 不在本账户支持模型集合中，请先在支持模型中声明该名字", mapping.TargetSupportedModel)}
		}
		// 组合矩阵：精确源 → 通配目标拒绝（无后缀可接）。
		if mapping.SourceMatchMode != supportMatchModePrefix && target.MatchMode == supportMatchModePrefix {
			return nil, &ValidationError{Message: fmt.Sprintf("模型映射 %s → %s 不允许精确源改写为通配目标（无后缀可拼接）", mapping.SourceModel, mapping.TargetSupportedModel)}
		}
		// 左右恒等拒绝（同模式同名，§6.2）。
		if mapping.SourceModel == target.Model && mapping.SourceMatchMode == target.MatchMode {
			return nil, &ValidationError{Message: fmt.Sprintf("模型映射左右恒等改写被拒绝：%s（%s）不能映射到自身", mapping.SourceModel, mapping.SourceMatchMode)}
		}
		// 映射源不得与任一支持项同名/通配重叠（含相同通配模式；§6.2）。
		for _, item := range items {
			if supportNamesOverlap(mapping.SourceMatchMode, mapping.SourceModel, item.MatchMode, item.Model) {
				return nil, &ValidationError{Code: codeAccountPublicModelConflict, Message: fmt.Sprintf("模型映射源 %s 与支持模型 %s 同名或通配重叠，一个名字在一个账户内只能是直连声明或别名之一，禁止映射遮蔽直连", mapping.SourceModel, item.Model)}
			}
		}
		entry := resolvedMappingWrite{
			source:          mapping.SourceModel,
			sourceMatchMode: mapping.SourceMatchMode,
			sourceFamily:    mapping.SourceEndpointFamily,
			targetName:      target.Model,
			targetFamily:    mapping.TargetEndpointFamily,
			enabled:         mapping.Enabled == nil || *mapping.Enabled,
		}
		key := entry.source + "\x00" + entry.sourceFamily
		if previous, exists := seenKeys[key]; exists {
			if previous.sourceMatchMode == entry.sourceMatchMode && previous.targetName == entry.targetName &&
				previous.targetFamily == entry.targetFamily && previous.enabled == entry.enabled {
				continue
			}
			return nil, &ValidationError{Message: fmt.Sprintf("模型映射自然键冲突：同一账户同一客户端名 %s（%s）只能指向一个目标", entry.source, entry.sourceFamily)}
		}
		seenKeys[key] = entry
		resolved = append(resolved, entry)
	}
	return resolved, nil
}

// ---- 持久化 ----

// supportModelRowID 按 (账户, upstream_model) 生成确定性行 ID（entryMappingRowID
// 同款 sha256 截断先例；(account_id, upstream_model) 唯一约束保证同键唯一）。
func supportModelRowID(accountID, upstreamModel string) string {
	summary := sha256.Sum256([]byte(accountID + "\x00" + upstreamModel))
	return "supmdl-" + hex.EncodeToString(summary[:12])
}

// removedSupportItem 是支持项收缩中被移除的项（级联映射披露输入）。
type removedSupportItem struct {
	id   string
	name string
}

// currentSupportItem 是账户当前支持项行（迁移/存量行的 id 不承诺
// supportModelRowID 计算值，收缩必须按实际行 id 删除）。
type currentSupportItem struct {
	id        string
	model     string
	matchMode string
}

// currentAccountSupportItemRows 读账户当前支持项行（实际 id/名字/模式，按名字排序）。
func (s *Store) currentAccountSupportItemRows(ctx context.Context, q queryer, accountID string) ([]currentSupportItem, error) {
	rows, err := q.QueryContext(ctx, s.bind(`SELECT id, upstream_model, match_mode FROM `+s.table("account_supported_models")+`
		WHERE account_id = ? ORDER BY upstream_model ASC`), accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []currentSupportItem{}
	for rows.Next() {
		var item currentSupportItem
		if err := rows.Scan(&item.id, &item.model, &item.matchMode); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// currentAccountSupportedItems 读账户当前支持项（名字/模式，按名字排序）。
func (s *Store) currentAccountSupportedItems(ctx context.Context, q queryer, accountID string) ([]accountscore.SupportedModelInput, error) {
	rows, err := s.currentAccountSupportItemRows(ctx, q, accountID)
	if err != nil {
		return nil, err
	}
	items := make([]accountscore.SupportedModelInput, 0, len(rows))
	for _, row := range rows {
		items = append(items, accountscore.SupportedModelInput{Model: row.model, MatchMode: row.matchMode})
	}
	return items, nil
}

// syncAccountSupportedItems 把账户支持项同步为最终集合（§5.4 事务序第二步）：
//   - 不在最终集合的现有项：先级联删除引用它们的遗留映射（返回被级联行供
//     changedFields 披露；显式提交映射引用已移除项的拒绝由调用方前置完成），
//     再删除支持项；
//   - 最终集合逐项 upsert（同名幂等，match_mode 变化就地更新）。
//
// 返回 (被移除项, 被级联删除的映射源描述, error)。
func (s *Store) syncAccountSupportedItems(ctx context.Context, q queryer, accountID string, items []accountscore.SupportedModelInput, nowISO string) ([]removedSupportItem, []string, error) {
	current, err := s.currentAccountSupportItemRows(ctx, q, accountID)
	if err != nil {
		return nil, nil, err
	}
	nextNames := map[string]bool{}
	for _, item := range items {
		nextNames[item.Model] = true
	}
	removed := []removedSupportItem{}
	for _, item := range current {
		if !nextNames[item.model] {
			removed = append(removed, removedSupportItem{id: item.id, name: item.model})
		}
	}
	cascaded := []string{}
	for _, item := range removed {
		rows, err := q.QueryContext(ctx, s.bind(`SELECT source_model, source_endpoint_family FROM `+s.table("account_entry_mappings")+`
			WHERE account_id = ? AND target_supported_model_id = ?`), accountID, item.id)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var source, family string
			if err := rows.Scan(&source, &family); err != nil {
				rows.Close()
				return nil, nil, err
			}
			cascaded = append(cascaded, source+"（"+family+"）")
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
		if _, err := q.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("account_entry_mappings")+`
			WHERE account_id = ? AND target_supported_model_id = ?`), accountID, item.id); err != nil {
			return nil, nil, err
		}
		if _, err := q.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("account_supported_models")+`
			WHERE account_id = ? AND id = ?`), accountID, item.id); err != nil {
			return nil, nil, err
		}
	}
	for _, item := range items {
		if _, err := q.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("account_supported_models")+`
			(account_id, id, upstream_model, match_mode, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (account_id, upstream_model) DO UPDATE SET match_mode = excluded.match_mode, updated_at = excluded.updated_at`),
			accountID, supportModelRowID(accountID, item.Model), item.Model, item.MatchMode, nowISO, nowISO); err != nil {
			return nil, nil, err
		}
	}
	return removed, cascaded, nil
}

// syncAccountEntryMappings 把账户映射整集合替换为校验通过的写入事实（§5.4 事务
// 序末步；target_supported_model_id 已由 validateAndResolveModelMappings 按最终
// 支持项解析）。目标连接是账户唯一启用连接（连接 ID 永不由客户端提交，§8）。
// target ID 按事务内支持项实际行 ID 解析（支持项先行同步，名称到 id 的映射
// 就此固定；存量行 id 不承诺计算值）。
func (s *Store) syncAccountEntryMappings(ctx context.Context, q queryer, accountID string, resolved []resolvedMappingWrite, nowISO string) error {
	itemRows, err := s.currentAccountSupportItemRows(ctx, q, accountID)
	if err != nil {
		return err
	}
	itemIDsByName := make(map[string]string, len(itemRows))
	for _, row := range itemRows {
		itemIDsByName[row.model] = row.id
	}
	if _, err := q.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("account_entry_mappings")+` WHERE account_id = ?`), accountID); err != nil {
		return err
	}
	for _, entry := range resolved {
		targetID, ok := itemIDsByName[entry.targetName]
		if !ok {
			return &ValidationError{Message: fmt.Sprintf("模型映射目标支持项 %s 不在本账户支持项集合中，无法落库", entry.targetName)}
		}
		// 多协议通用账户每协议族一条连接：映射目标连接按目标端点族解析，
		// 保证 messages 映射落 anthropic 连接、responses 映射落 openai 连接。
		connectionID, err := s.resolveEntryConnectionIDForMappingFamily(ctx, q, accountID, entry.targetFamily)
		if err != nil {
			return err
		}
		enabled := 1
		if !entry.enabled {
			enabled = 0
		}
		if _, err := q.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("account_entry_mappings")+`
			(id, account_id, source_model, source_match_mode, source_endpoint_family,
			 target_connection_id, target_supported_model_id, target_endpoint_family,
			 enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (account_id, source_model, source_endpoint_family) DO NOTHING`),
			entryMappingRowID(accountID, entry.source, entry.sourceFamily),
			accountID, entry.source, entry.sourceMatchMode, entry.sourceFamily,
			connectionID, targetID, entry.targetFamily,
			enabled, nowISO, nowISO); err != nil {
			return err
		}
	}
	return nil
}

// resolveAccountEntryConnectionID 解析账户唯一启用连接（映射目标连接；
// 单连接契约，§8）。未启用连接时显式 400。
func (s *Store) resolveAccountEntryConnectionID(ctx context.Context, q queryer, accountID string) (string, []string, error) {
	connectionID, err := s.resolveEntryConnectionID(ctx, q, accountID, "")
	if err != nil {
		return "", nil, err
	}
	modes, err := s.entryConnectionEndpointModes(ctx, q, connectionID)
	if err != nil {
		return "", nil, err
	}
	return connectionID, modes, nil
}

// resolveHealthCheckSupportModelID 在事务内把检查模型名字解析为本账户支持项
// ID（复合外键 accounts(id, health_check_supported_model_id) 的引用目标）。
func (s *Store) resolveHealthCheckSupportModelID(ctx context.Context, q queryer, accountID, modelName string) (string, error) {
	var id string
	err := q.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("account_supported_models")+`
		WHERE account_id = ? AND upstream_model = ? AND match_mode = 'exact'`), accountID, modelName).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", &ValidationError{Message: fmt.Sprintf("账户检查模型 %s 不在本账户支持模型集合内，或不是精确（exact）项", modelName)}
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

// replaceAccountHealthCheckModel 是 accountstransfer 移植端口的检查模型写入口
// （批量编辑改支持模型/显式改检查模型时，同一事务内按支持项名字回填
// health_check_supported_model_id）。调用方保证：名字属于该账户事务内最终
// 支持项集合的 exact 项（解析失败按 400 上抛使整批回滚）；授权实例账户不得
// 到达本函数（实例检查模型恒 NULL，guard 触发器终态兜底）。
func (s *Store) replaceAccountHealthCheckModel(ctx context.Context, q queryer, accountID, modelName, nowISO string) error {
	modelID, err := s.resolveHealthCheckSupportModelID(ctx, q, accountID, modelName)
	if err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, s.bind(`UPDATE `+s.table("accounts")+`
		SET health_check_supported_model_id = ?, updated_at = ?
		WHERE id = ?`), modelID, nowISO, accountID); err != nil {
		return err
	}
	return nil
}
