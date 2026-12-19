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

// businessCheckProtocolForDriver 是模型检测的纯协议准入解析：preset 与健康
// 检查 endpoint mode 派生唯一的检测协议（modelcheckprotocol.Protocol，仅 4 个
// 协议族）与连接 profile ID。项目已无内置模型目录/检测 profile 注册表——
// 检测协议只由 (preset, mode) 决定：
//  1. preset 必须在 registry 登记且能映射出 profile ID；
//  2. endpointMode 必须属于 8 个标准文本模式（responses/chat/messages/
//     generate_content × json/sse）；媒体、工具、附属能力模式一律拒绝；
//  3. checkMode 必须被该 preset 在 chat 域的词表允许（contracts.AllowedModes）。
//     2026-12-19 双形态契约（设计 §4.1 条件②）：endpointMode 只用于解析
//     协议，preset 词表校验对象由调用方指定——生产路径恒同时校验派生的流式
//     执行形态与非流式（JSON）形态（businessCheckStreamingProtocolForDriver），
//     不再校验账户形态本身。
//
// driver 非空时追加完整连接组合校验：IsAllowedConnectorCombo(driver, preset,
// chat)。driver 为空时跳过组合校验（由调用方另行校验 connection_driver_code）。
func businessCheckProtocolForDriver(driver, preset, endpointMode, checkMode string) (modelcheckprotocol.Protocol, string, bool) {
	profileID, ok := businessCheckProfileID(preset)
	if !ok {
		return "", "", false
	}
	// endpointMode 必须精确匹配 8 个标准文本模式词表：ProtocolForEndpointMode
	// 仅在内部 trim 后解析协议；字面锁定（列值带空白即脏数据，fail closed
	// 不静默修整后放行）由 businessCheckStreamingProtocolForDriver 对协议
	// 派生的 json/sse pair 执行。preset 词表校验对象是调用方指定的
	// checkMode——生产路径恒传派生的流式执行形态。
	protocol, ok := modelcheckprotocol.ProtocolForEndpointMode(endpointMode)
	if !ok {
		// 非 8 标准文本模式（媒体/工具/跨协议/未支持形态）不是检测目标。
		return "", "", false
	}
	if !presetAllowsEndpointMode(strings.TrimSpace(preset), checkMode) {
		return "", "", false
	}
	if trimmedDriver := strings.TrimSpace(driver); trimmedDriver != "" && !contracts.IsAllowedConnectorCombo(trimmedDriver, strings.TrimSpace(preset), contracts.DomainChat) {
		return "", "", false
	}
	return protocol, profileID, true
}

// businessCheckStreamingProtocolForDriver 解析模型检测双形态契约下的检测协议
// 与辅助流式执行形态（设计 §4.1 准入条件①②）：endpointMode 仅用于派生检测
// 协议（条件①，8 个标准文本模式均可解析），辅助探针执行形态为派生流式变体
// EndpointModeForProtocol(protocol, true)、题库两跳形态为同协议派生非流式变体
// EndpointModeForProtocol(protocol, false)；preset 词表与连接组合校验必须
// 同时允许这两种形态（条件②）。函数名保留历史 Streaming 名称以减少调用点
// 扩散，注释即权威语义。返回 (协议, 连接 profile ID, 流式执行形态, ok)。
func businessCheckStreamingProtocolForDriver(driver, preset, endpointMode string) (modelcheckprotocol.Protocol, string, string, bool) {
	protocol, ok := modelcheckprotocol.ProtocolForEndpointMode(endpointMode)
	if !ok {
		return "", "", "", false
	}
	// 条件①的字面锁定：账户检查形态必须精确等于 8 个标准文本模式之一。
	// ProtocolForEndpointMode 内部 trim，列值带空白即脏数据——按协议派生的
	// json/sse pair 字面比较，不静默修整后放行。
	if endpointMode != modelcheckprotocol.EndpointModeForProtocol(protocol, true) && endpointMode != modelcheckprotocol.EndpointModeForProtocol(protocol, false) {
		return "", "", "", false
	}
	streamingMode := modelcheckprotocol.EndpointModeForProtocol(protocol, true)
	jsonMode := modelcheckprotocol.EndpointModeForProtocol(protocol, false)
	_, profileID, ok := businessCheckProtocolForDriver(driver, preset, endpointMode, streamingMode)
	if !ok {
		return "", "", "", false
	}
	if _, _, ok := businessCheckProtocolForDriver(driver, preset, endpointMode, jsonMode); !ok {
		return "", "", "", false
	}
	return protocol, profileID, streamingMode, true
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
