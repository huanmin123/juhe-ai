package modelcheckowner

import (
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// businessCheckProfileID 解析账户健康检查连接 preset 的确定性身份
// provider_protocol_profile_id。preset→profile ID 唯一映射在 shared/contracts
// registry；未登记 preset（媒体 preset 等）返回 false，调用方 fail closed。
// profile ID 只作为连接身份（可信对比同连接约束、认证策略入参），不再代表
// 任何模型清单。
func businessCheckProfileID(preset string) (string, bool) {
	return contracts.PresetProfileID(strings.TrimSpace(preset))
}

// businessCheckPresetForProfileID 反查 registry 的 preset↔profile 唯一映射。
func businessCheckPresetForProfileID(profileID string) (string, bool) {
	return contracts.PresetForProfileID(profileID)
}

// businessCheckProtocol 是模型检测的纯协议准入解析：preset 与健康检查
// endpoint mode 派生唯一的检测协议（modelcheckprotocol.Protocol，仅 4 个协议
// 族）与连接 profile ID。项目已无内置模型目录/检测 profile 注册表——检测
// 协议只由 (preset, mode) 决定：
//  1. preset 必须在 registry 登记且能映射出 profile ID；
//  2. mode 必须属于 8 个标准文本模式（responses/chat/messages/generate_content
//     × json/sse）；媒体、工具、附属能力模式一律拒绝；
//  3. mode 必须被该 preset 在 chat 域的词表允许（contracts.AllowedModes，即
//     preset 声明允许该模式）。
//
// 不同 driver 的组合差异由调用方的连接 driver 校验承担（需要完整组合校验时
// 使用 businessCheckProtocolForDriver）。
func businessCheckProtocol(preset, endpointMode string) (modelcheckprotocol.Protocol, string, bool) {
	return businessCheckProtocolForDriver("", preset, endpointMode)
}

// businessCheckProtocolForDriver 在 businessCheckProtocol 之上追加完整连接
// 组合校验：IsAllowedConnectorCombo(driver, preset, chat)。driver 为空时跳过
// 组合校验（由调用方另行校验 connection_driver_code）。
func businessCheckProtocolForDriver(driver, preset, endpointMode string) (modelcheckprotocol.Protocol, string, bool) {
	profileID, ok := businessCheckProfileID(preset)
	if !ok {
		return "", "", false
	}
	// endpointMode 必须精确匹配 8 个标准文本模式词表：ProtocolForEndpointMode
	// 仅在内部 trim 后解析协议，preset 词表比较仍使用原值；列值带空白即脏数据，
	// 最终在 presetAllowsEndpointMode 处 fail closed（不静默修整后放行）。
	protocol, ok := modelcheckprotocol.ProtocolForEndpointMode(endpointMode)
	if !ok {
		// 非 8 标准文本模式（媒体/工具/跨协议/未支持形态）不是检测目标。
		return "", "", false
	}
	if !presetAllowsEndpointMode(strings.TrimSpace(preset), endpointMode) {
		return "", "", false
	}
	if trimmedDriver := strings.TrimSpace(driver); trimmedDriver != "" && !contracts.IsAllowedConnectorCombo(trimmedDriver, strings.TrimSpace(preset), contracts.DomainChat) {
		return "", "", false
	}
	return protocol, profileID, true
}

// presetAllowsEndpointMode 报告 preset 在 chat 域的 registry 词表是否允许该
// endpoint mode（AllowedModes(chat, preset)）。未知 preset 返回 false。
func presetAllowsEndpointMode(preset, mode string) bool {
	if mode == "" {
		return false
	}
	for _, allowed := range contracts.AllowedModes(contracts.DomainChat, preset) {
		if allowed == mode {
			return true
		}
	}
	return false
}

// businessCheckEndpointModeCombos 是账户候选 SQL 谓词的数据源：registry
// AllowedEndpointModeCombos() 中属于 8 个标准文本模式的 (driver, preset,
// mode) 组合。组合值全部来自编译期 registry，生成的 SQL 保持参数无关。
func businessCheckEndpointModeCombos() []contracts.EndpointModeCombo {
	combos := contracts.AllowedEndpointModeCombos()
	filtered := make([]contracts.EndpointModeCombo, 0, len(combos))
	for _, combo := range combos {
		if _, ok := modelcheckprotocol.ProtocolForEndpointMode(combo.Mode); ok {
			filtered = append(filtered, combo)
		}
	}
	return filtered
}
