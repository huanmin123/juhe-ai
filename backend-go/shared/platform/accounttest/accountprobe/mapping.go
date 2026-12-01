package accountprobe

import (
	"strings"

	shared "github.com/huanminabc/juhe-ai/backend-go-platform/accountmodel"
)

// exactSupportedModelNames 从探针视图的支持模型名单里筛出 exact 具体名。
// 保存账户由 proberepo 只装载 exact 行；草稿信封同时携带 exact + prefix，
// 这里过滤末尾单星模式后再交给锚点守卫与映射解析。
func exactSupportedModelNames(names []string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		text := strings.TrimSpace(name)
		if text == "" || strings.Contains(text, "*") {
			continue
		}
		out = append(out, text)
	}
	return out
}

// MappingResolution 是一次账户模型映射命中的解析结果。OutboundEndpointFamily
// 是探针实际应使用的上游协议族（Gemini stream_generate_content → generate_content
// 归一后可能与源族不同，调用方需据此切换 endpoint mode）。
type MappingResolution struct {
	OutboundModel          string
	OutboundEndpointFamily string
	SourceMatchMode        string
	TargetMatchMode        string
	MappingIndex           int
}

// ResolveModelMapping 复用共享 accountmodel.ResolveMapping（与 gateway 运行时
// 完全同一实现），把探针 DTO 转成共享映射行后解析。探针只关心映射侧命中：
// 合法配置禁止映射源与支持项同名/通配重叠（§6.2），exact 支持项直连优先与
// prefix 支持项竞争不会与映射同时命中同一请求。调用方必须传入账户的 exact
// 支持项做锚点守卫，纯通配异常账户不参与映射（与 gateway Resolve 同口径）。
//
// 返回 false 表示本次请求没有可应用的映射（调用方保持请求原名，人工测试
// 允许直接测试目录内未加入支持项的模型）。
func ResolveModelMapping(requestedModel, requestedEndpointFamily string, exactSupports []string, mappings []ModelMapping) (MappingResolution, bool) {
	converted := make([]shared.Mapping, 0, len(mappings))
	for index := range mappings {
		mapping := &mappings[index]
		targetModel := strings.TrimSpace(mapping.UpstreamModel)
		targetMode := strings.TrimSpace(mapping.TargetMatchMode)
		if targetMode == "" {
			// 与网关 NormalizeMatchMode 同口径：缺省按 exact。草稿解析在信封
			// 缺 targetMatchMode 时已按目标末尾单星推导并写入 DTO，此处不再
			// 二次推导，避免旧行上的星号目标被探针误当成合法 prefix 目标。
			targetMode = shared.MatchModeExact
		}
		converted = append(converted, shared.Mapping{
			SourceModel:          strings.TrimSpace(mapping.SourceModel),
			SourceMatchMode:      strings.TrimSpace(mapping.SourceMatchMode),
			SourceEndpointFamily: strings.TrimSpace(mapping.SourceEndpointFamily),
			TargetModel:          targetModel,
			TargetMatchMode:      targetMode,
			TargetEndpointFamily: strings.TrimSpace(mapping.UpstreamEndpointFamily),
			// proberepo 装载与草稿解析均只保留启用行，DTO 不再携带 enabled。
			Enabled: true,
		})
	}
	resolution, ok := shared.ResolveMapping(requestedModel, requestedEndpointFamily, exactSupports, converted)
	if !ok {
		return MappingResolution{}, false
	}
	return MappingResolution{
		OutboundModel:          resolution.OutboundModel,
		OutboundEndpointFamily: resolution.TargetEndpointFamily,
		SourceMatchMode:        resolution.SourceMatchMode,
		TargetMatchMode:        resolution.TargetMatchMode,
		MappingIndex:           resolution.MappingIndex,
	}, true
}
