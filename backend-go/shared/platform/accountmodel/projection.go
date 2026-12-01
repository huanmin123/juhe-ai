package accountmodel

import "sort"

// AccountDeclarations 是单个模型事实主体的声明集合（支持项 + 映射行）。
// 展示投影必须先按账户分桶：纯通配（无 exact 锚点）账户属于数据异常，不得
// 贡献任何成员；跨账户合并后再判定会丢失这一语义。
type AccountDeclarations struct {
	ExactSupports  []string
	PrefixSupports []string
	Mappings       []Mapping
}

// ProjectAccounts 按账户分别执行 §7.1 投影后取并集（去重升序）。没有 exact
// 锚点的账户整体跳过（§8 数据异常不产出候选/成员）；其余账户的 exact 支持项、
// prefix 目录投影与映射源投影分别加入。
func ProjectAccounts(accounts []AccountDeclarations, platformCatalog []string) []string {
	out := map[string]struct{}{}
	for index := range accounts {
		account := &accounts[index]
		if len(account.ExactSupports) == 0 {
			continue
		}
		for _, name := range ProjectDeclaredModels(account.ExactSupports, account.PrefixSupports, account.Mappings, platformCatalog) {
			out[name] = struct{}{}
		}
	}
	names := make([]string, 0, len(out))
	for name := range out {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ProjectDeclaredModels 计算账户声明对外的“具体名”并集（自定义模型与模型映射
// 设计 §7.1；/v1/models 与分组模型参考共用同一投影函数）：
//
//   - exact 支持项：名字直接加入，不要求目录存在；
//   - prefix 支持项：不返回星号字面量，仅把 platformCatalog 中命中前缀体的
//     具体名加入（目录无匹配就不显示该模式）；
//   - 启用映射的 exact 源：源名直接加入（映射源是客户端可见的具体名），但
//     目标必须是 exact（exact→prefix 为非法配置，不投影）；
//   - 启用映射的 prefix 源：目标为 prefix 时，把目录中命中目标前缀体的具体名
//     替换成源前缀得到客户端名；目标为 exact 时没有有限目录投影，不加入；
//   - 停用映射、不可映射源族、越界 family pair、左右恒等改写与非法出站名
//     一律跳过，不展示不可请求的名字。
//
// platformCatalog 必须只含平台目录 status='active' 的具体 upstream_model
// （调用方负责 scope/active 过滤）；本函数不读 public_model、价格或可见性。
// 返回去重升序切片，空输入返回空切片（非 nil）。
func ProjectDeclaredModels(exactSupports []string, prefixSupports []string, mappings []Mapping, platformCatalog []string) []string {
	catalog := make([]string, 0, len(platformCatalog))
	for _, name := range platformCatalog {
		if IsValidOutboundName(name) {
			catalog = append(catalog, name)
		}
	}

	out := map[string]struct{}{}
	add := func(name string) {
		if IsValidOutboundName(name) {
			out[name] = struct{}{}
		}
	}

	for _, name := range exactSupports {
		add(name)
	}
	for _, pattern := range prefixSupports {
		body, ok := PrefixPatternBody(pattern)
		if !ok {
			continue
		}
		for _, concrete := range catalog {
			if prefixHit(concrete, body) {
				add(concrete)
			}
		}
	}
	for index := range mappings {
		mapping := &mappings[index]
		if !projectionMappingEligible(mapping) {
			continue
		}
		sourceMode, _ := NormalizeMatchMode(mapping.SourceMatchMode)
		targetMode, _ := NormalizeMatchMode(mapping.TargetMatchMode)
		switch sourceMode {
		case MatchModeExact:
			// exact→prefix 无后缀可接，配置非法；只投影 exact→exact。
			if targetMode == MatchModeExact {
				add(mapping.SourceModel)
			}
		case MatchModePrefix:
			if targetMode != MatchModePrefix {
				// prefix→exact 出站名固定，没有有限的客户端名投影。
				continue
			}
			sourceBody, sourceOK := PrefixPatternBody(mapping.SourceModel)
			targetBody, targetOK := PrefixPatternBody(mapping.TargetModel)
			if !sourceOK || !targetOK {
				continue
			}
			for _, concrete := range catalog {
				if !prefixHit(concrete, targetBody) {
					continue
				}
				suffix := concrete[len(targetBody):]
				add(sourceBody + suffix)
			}
		}
	}

	names := make([]string, 0, len(out))
	for name := range out {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// projectionMappingEligible 是展示投影的映射行有效性：启用、模式词表合法、
// 源族可映射、family pair 属 §6.2 十对、左右非恒等。目标支持项是否仍存在由
// 调用方的复合外键读取保证；目标名非法会在投影时被 IsValidOutboundName 拒绝。
func projectionMappingEligible(mapping *Mapping) bool {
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
	if !IsProtocolEquivalentFamilyPair(mapping.SourceEndpointFamily, mapping.TargetEndpointFamily) {
		return false
	}
	return !mappingRewriteIsIdentity(mapping)
}
