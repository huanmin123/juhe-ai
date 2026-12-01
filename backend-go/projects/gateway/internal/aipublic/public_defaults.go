package aipublic

// 公开接口（/__aipublic__）的协议维度派生：目标 schema 不再持久化账户类型与
// 档案行，账户身份 = vendor + capabilityDomain(chat) + protocolFamily。协议族
// 由 registry 的 (driver, domain) 组合唯一确定；providerProtocolProfileId 仅
// 作为历史档案别名映射到协议族，不再落库。

import (
	"errors"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
)

// PublicDerivedProtocolProfile 是公开 basic tab 的单协议档案投影（target
// schema 下档案身份来自 registry，不再是数据行）。
type PublicDerivedProtocolProfile struct {
	ID                      string
	Name                    string
	Enabled                 bool
	ProtocolFamily          string
	ProtocolCode            string
	ProtocolVersion         string
	BaseURL                 string
	DefaultHealthCheckModel string
	Capabilities            []string
	EndpointFamilies        []PublicProviderEndpointFamily
	// ProtocolFaces 是该 preset 在 chat 域可选协议面（registry 面声明投影，
	// 2026-11-30 账户协议面选择改造）：face 级只读展示，保留既有协议族字段。
	ProtocolFaces []contracts.ProtocolFace
}

// publicResolveProtocolFamily 解析公开创建面的协议族：显式 protocolFamily 优先；
// 历史 providerProtocolProfileId 映射后必须与之一致；都缺省时取该 vendor ×
// chat 域 registry 首个协议族。未注册组合一律拒绝（写链同源校验）。
func publicResolveProtocolFamily(vendorCode, requestedFamily, profileID string) (string, error) {
	driver := publicDriverForVendor(vendorCode)
	if driver == "" {
		return "", errors.New("不支持的供应商：" + vendorCode)
	}
	family := strings.ToLower(strings.TrimSpace(requestedFamily))
	if strings.TrimSpace(profileID) != "" {
		resolved, err := publicFamilyForProfile(vendorCode, profileID)
		if err != nil {
			return "", err
		}
		if family != "" && family != resolved {
			return "", errors.New("protocolFamily 与 providerProtocolProfileId 不一致")
		}
		family = resolved
	}
	if family == "" {
		// 默认族取 vendor 新建默认连接 preset，而不是注册表字典序首族：
		// DeepSeek / GLM / Moonshot 的 Anthropic 档排在 OpenAI 档之前。
		if defaultPreset := contracts.DefaultProtocolProfileForVendor(vendorCode); defaultPreset != "" {
			if defaultFamily, ok := contracts.ProtocolFamilyForPreset(defaultPreset); ok &&
				contracts.IsAllowedProtocolFamily(driver, contracts.DomainChat, defaultFamily) {
				return defaultFamily, nil
			}
		}
		families := contracts.ProtocolFamiliesForDriverDomain(driver, contracts.DomainChat)
		if len(families) == 0 {
			return "", errors.New("供应商未配置协议组合：" + vendorCode)
		}
		family = families[0]
	}
	if !contracts.IsAllowedProtocolFamily(driver, contracts.DomainChat, family) {
		return "", errors.New("协议 " + family + " 在供应商 " + vendorCode + " 的 chat 能力域不可用")
	}
	return family, nil
}

// publicRequestedProtocolFamily 返回交给 publicResolveProtocolFamily 的请求协议族：
// 显式 protocolFamily / providerProtocolProfileId 是主选择器，原样返回；两者都
// 缺省且显式提交了 protocolFace 时，先按协议映射协议族（messages→anthropic、
// generate_content→gemini、chat_completions/responses→openai），与管理面创建链
// 「协议反推协议族」同口径（接口契约：公开 API protocolFace 与创建载荷同口径）——
// 否则非默认族的协议（如 DeepSeek 的 Messages）会被默认族拦成 400「协议无效」。
// 协议不在词表时返回空串，仍走默认族并由创建链按「协议无效」拒绝。
func publicRequestedProtocolFamily(requestedFamily, profileID, protocolFace string) string {
	if strings.TrimSpace(requestedFamily) != "" || strings.TrimSpace(profileID) != "" {
		return requestedFamily
	}
	return contracts.ProtocolFamilyForFace(strings.ToLower(strings.TrimSpace(protocolFace)))
}

// publicFamilyForProfile 把历史档案 ID 解析为该 vendor 的 chat 协议族；档案
// 不属于该 vendor 或没有对话组合时返回错误。
func publicFamilyForProfile(vendorCode, profileID string) (string, error) {
	preset, ok := contracts.PresetForProfileID(strings.TrimSpace(profileID))
	if !ok {
		return "", errors.New("供应商未配置协议档案：" + vendorCode)
	}
	driver := publicDriverForVendor(vendorCode)
	if driver == "" {
		return "", errors.New("不支持的供应商：" + vendorCode)
	}
	if !contracts.IsAllowedConnectorCombo(driver, preset, contracts.DomainChat) {
		return "", errors.New("供应商未配置协议档案：" + vendorCode)
	}
	family, ok := contracts.ProtocolFamilyForPreset(preset)
	if !ok {
		return "", errors.New("协议档案无法识别：" + profileID)
	}
	return family, nil
}

// publicDriverForVendor 映射 vendor → connection_driver_code（registry 身份表，
// 设计 §1）。十家真实厂商与 generic 的 driver 与 vendor 同名；未注册 vendor
// 返回空串由调用方拒绝。
func publicDriverForVendor(vendorCode string) string {
	switch vendorCode {
	case contracts.VendorGPT:
		return contracts.DriverGPT
	case contracts.VendorXAI:
		return contracts.DriverXAI
	case contracts.VendorDeepSeek:
		return contracts.DriverDeepSeek
	case contracts.VendorAnthropic:
		return contracts.DriverAnthropic
	case contracts.VendorGemini:
		return contracts.DriverGemini
	case contracts.VendorGLM:
		return contracts.DriverGLM
	case contracts.VendorMiniMax:
		return contracts.DriverMiniMax
	case contracts.VendorVolcengine:
		return contracts.DriverVolcengine
	case contracts.VendorQwen:
		return contracts.DriverQwen
	case contracts.VendorMoonshot:
		return contracts.DriverMoonshot
	// 2026-12-02 通用中转批：公开 API 可显式传 providerCode=generic（多协议仅
	// 管理面，公开面仍是单 protocolFace）。
	case contracts.VendorGeneric:
		return contracts.DriverGeneric
	default:
		return ""
	}
}

// publicDerivedProtocolProfiles 按 vendor 派生公开 basic tab 的协议档案列表：
// 每个协议族一条，baseUrl 取 registry preset 默认值，capabilities 取协议面，
// endpointFamilies 取该 preset 的允许端点形态（chat 域）。
func publicDerivedProtocolProfiles(vendorCode string) []PublicDerivedProtocolProfile {
	driver := publicDriverForVendor(vendorCode)
	if driver == "" {
		return nil
	}
	families := contracts.ProtocolFamiliesForDriverDomain(driver, contracts.DomainChat)
	profiles := make([]PublicDerivedProtocolProfile, 0, len(families))
	for _, family := range families {
		preset, ok := contracts.PresetForDriverDomainFamily(driver, contracts.DomainChat, family)
		if !ok {
			continue
		}
		profileID, ok := contracts.PresetProfileID(preset)
		if !ok {
			continue
		}
		protocolCode, protocolVersion := publicProtocolOfFamily(family)
		surface := publicSurfaceOfPreset(preset)
		capabilities := []string{}
		if surface != "" {
			capabilities = append(capabilities, surface)
		}
		endpointFamilies := []PublicProviderEndpointFamily{}
		for _, mode := range contracts.AllowedModes(contracts.DomainChat, preset) {
			endpointFamilies = append(endpointFamilies, PublicProviderEndpointFamily{Code: mode, Name: mode})
		}
		profiles = append(profiles, PublicDerivedProtocolProfile{
			ID:                      profileID,
			Name:                    publicProtocolFamilyName(family),
			Enabled:                 true,
			ProtocolFamily:          family,
			ProtocolCode:            protocolCode,
			ProtocolVersion:         protocolVersion,
			BaseURL:                 contracts.PresetDefaultBaseURL(preset),
			DefaultHealthCheckModel: "",
			Capabilities:            capabilities,
			EndpointFamilies:        endpointFamilies,
			ProtocolFaces:           contracts.ProtocolFacesForPresetDomain(preset, contracts.DomainChat),
		})
	}
	return profiles
}

func publicProtocolFamilyName(family string) string {
	switch family {
	case contracts.ProtocolFamilyOpenAI:
		return "OpenAI"
	case contracts.ProtocolFamilyAnthropic:
		return "Anthropic"
	case contracts.ProtocolFamilyGemini:
		return "Gemini"
	case contracts.ProtocolFamilyMedia:
		return "媒体"
	default:
		return family
	}
}

// publicProtocolOfFamily 由协议族推出 (protocol_code, protocol_version)：
// openai→openai/v1、anthropic→anthropic/v1、gemini→gemini/v1beta；纯媒体
// 协议面无对外协议标识。
func publicProtocolOfFamily(family string) (string, string) {
	switch family {
	case contracts.ProtocolFamilyOpenAI:
		return "openai", "v1"
	case contracts.ProtocolFamilyAnthropic:
		return "anthropic", "v1"
	case contracts.ProtocolFamilyGemini:
		return "gemini", "v1beta"
	default:
		return "", ""
	}
}

func publicSurfaceOfPreset(preset string) string {
	for _, combo := range contracts.AllowedConnectorCombos() {
		if combo.Preset == preset && combo.Domain == contracts.DomainChat {
			return combo.Surface
		}
	}
	return ""
}
