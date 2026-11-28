package accounts

// 凭据声明集读取工具（原「Provider 模型目录校验域」文件）。目录断言
// （assertAccountSupportedModelsInProviderCatalog /
// assertAccountModelMappingsInProviderCatalog，切 models 表的目录/计价门）
// 已随自定义模型与模型映射设计 §3「目录不是门禁」+ §11.5（P2b2）拆除：
// 支持项/映射/检查模型校验收敛到 supported_models.go 的事务内写路径
// （buildSupportModelSet / validateAndResolveModelMappings / 检查模型 exact
// 成员解析），accountstransfer 的批量与导入链经同族端口复用同一套校验。
//
// gpt 请求覆盖（service_tier_override / reasoning_effort_override）的目录
// 断言层（归档 account-gpt-request-overrides.validation.ts）已于 2026-10-18
// 简化定案删除：值域改为协议族全集（shared/platform requestoverride），在
// 写入面凭据归一化（credentials_normalize.go
// normalizeGPTAccountRequestOverrides）执行「token 形状 + 协议族值域」，
// 最终上游模型是否支持该档位由运行时降级/跳过，模型目录不再参与写入面
// 判定；Gemini Interactions-only 守卫同步收拢到同一处。

// credentialEndpointModes mirrors endpointModesFromCredentials: the
// supported_endpoint_modes array when the credential value is one (either the
// stored []string shape or the decoded-JSON []any shape); nil otherwise.
func credentialEndpointModes(credentials Credentials) []string {
	value, ok := credentials["supported_endpoint_modes"]
	if !ok || value == nil {
		return nil
	}
	switch typed := value.(type) {
	case []string:
		out := []string{}
		for _, item := range typed {
			if item != "" {
				out = append(out, item)
			}
		}
		return out
	case []any:
		out := []string{}
		for _, item := range typed {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}
