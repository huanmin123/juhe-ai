package accounts

// 账户级协议上下文推导（供应商与上游协议面重构设计 §1.1/§2.1/§9.3）。旧
// requireEnabledProviderProtocolProfile 从 provider_protocol_profiles 行读取
// (protocol_code, protocol_version, profile id)——该表已随目标 schema 退役
// （§9.3），写链不再查库取协议身份。语义替代：connection_preset_code 是 §1.1
// 编译期 registry 注册值，与旧 profile ID 一一对应（与 `legacybusinessimport`
// 的 legacyProfilePresets 同表），registry surface
// 即 (protocol_code, protocol_version)。
//
//   - 创建链（携 connections 载荷）：deriveConnectionProtocolContext 取载荷序
//     第一个非纯媒体连接的 registry surface 组装账户级上下文（过渡期
//     accounts.protocol_code / protocol_version 列与 legacy 写侧词表机器的
//     喂参；多连接跨协议面账户以首个文本连接为准，连接行自身仍逐行携带
//     registry surface，协议事实归属连接行）。
//   - 草稿/探针链（无 connections 载荷，model-catalog/refresh、balance/test-
//     draft）：载荷显式携带 providerProtocolProfileId 时按入参 ID 反查协议
//     上下文（draftProtocolContext，#B4 ⑩——gemini openai_chat 存量账户曾
//     被 vendor 默认 native 归一、openai 族端点模式落词表外 400）；无入参
//     或入参 ID 词表外回落 vendorDefaultProtocolContext（vendor 语义默认
//     档案，与退役前各 vendor 的默认 profile 行一致）。
//
// 本推导是 protocol 列退役（§9.11 后续切片）前的过渡投影；纯媒体集合无 pin，
// profileID 留空——媒体用 openai 族协议对（surface 为空时由媒体缺省兜底）。

import (
	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// protocolContext 是账户级协议上下文（accounts.protocol_code/protocol_version
// 列与 legacy 谓词族的过渡喂参）。
type protocolContext struct {
	protocolCode    string
	protocolVersion string
	profileID       string
}

// predicate 投影为 legacy 谓词入参（providerCode 由调用方按账户语义补齐）。
func (c protocolContext) predicate(providerCode string) protocolPredicateInput {
	return protocolPredicateInput{
		providerCode:              providerCode,
		protocolCode:              c.protocolCode,
		protocolVersion:           c.protocolVersion,
		providerProtocolProfileID: c.profileID,
	}
}

// openAIProtocolContext 是无 pin 的 openai 族上下文（纯媒体连接集合的协议对）。
func openAIProtocolContext() protocolContext {
	return protocolContext{
		protocolCode:    accountscore.OpenAIProtocolCode,
		protocolVersion: accountscore.OpenAIProtocolVersion,
	}
}

// surfaceProtocolContext 拆分 registry surface → 协议上下文（无 pin）。
func surfaceProtocolContext(surface string) (protocolContext, bool) {
	switch surface {
	case contracts.SurfaceOpenAIV1:
		return protocolContext{
			protocolCode:    accountscore.OpenAIProtocolCode,
			protocolVersion: accountscore.OpenAIProtocolVersion,
		}, true
	case contracts.SurfaceAnthropicV1:
		return protocolContext{
			protocolCode:    accountscore.AnthropicProtocolCode,
			protocolVersion: accountscore.AnthropicProtocolVersion,
		}, true
	case contracts.SurfaceGeminiV1Beta:
		return protocolContext{
			protocolCode:    accountscore.GeminiProtocolCode,
			protocolVersion: accountscore.GeminiProtocolVersion,
		}, true
	}
	return protocolContext{}, false
}

// protocolContextForPreset 把 registry preset 投影为协议上下文：协议对取自
// preset 注册的协议面（纯媒体 preset 无协议面，按媒体适配器的 OpenAI 形态
// 落 openai 族），档案 pin 取 registry 的 ProfileID。未知 preset 返回 false，
// 由调用方决定回落或 fail-closed。
func protocolContextForPreset(preset string) (protocolContext, bool) {
	surface, ok := contracts.PresetProtocolSurface(preset)
	if !ok {
		return protocolContext{}, false
	}
	context := openAIProtocolContext()
	if surface != "" {
		surfaceContext, ok := surfaceProtocolContext(surface)
		if !ok {
			return protocolContext{}, false
		}
		context = surfaceContext
	}
	context.profileID, _ = contracts.PresetProfileID(preset)
	return context, true
}

// deriveConnectionProtocolContext 从解析后的连接集合推导账户级协议上下文：
// 载荷序第一个「有档案 pin 或非纯媒体 surface」的连接定 (protocol, version,
// pin)。纯媒体预设（minimax_media / volcengine_openspeech，surface 为空）凭
// registry ProfileID 落 pin，协议对退 openai 族（媒体 adapter 的上游面恒为
// OpenAI 形态，媒体设计 §9）；无 pin 无 surface（纯媒体集合）退 openai 族
// 无 pin 上下文。
func deriveConnectionProtocolContext(resolved []resolvedConnection) protocolContext {
	for _, connection := range resolved {
		pin, _ := contracts.PresetProfileID(connection.preset)
		if pin == "" && connection.surface == "" {
			continue
		}
		context, ok := surfaceProtocolContext(connection.surface)
		if !ok {
			context = openAIProtocolContext()
		}
		context.profileID = pin
		return context
	}
	return openAIProtocolContext()
}

// draftProtocolContext 解析草稿链（model-catalog/refresh、balance/test-draft
// 的 prepareBalanceDraft）协议上下文：载荷显式携带 providerProtocolProfileId
// 时按 registry 的 profile↔preset 唯一映射反查（修复 #B4 ⑩：gemini
// openai_chat 存量账户带 openai 族端点模式草稿，曾被 vendor 默认 native 上下
// 文归一进 gemini 词表 → 组合词表外 400）；无入参或入参 ID 词表外回落 vendor
// 默认——无入参路径行为不变，词表外 ID 无协议事实可推导，不新增 400 路径。
func draftProtocolContext(providerCode, profileID string) protocolContext {
	if profileID != "" {
		if preset, ok := contracts.PresetForProfileID(profileID); ok {
			if context, ok := protocolContextForPreset(preset); ok {
				return context
			}
		}
	}
	return vendorDefaultProtocolContext(providerCode)
}

// vendorDefaultProtocolContext 是草稿/探针链（无 connections 载荷）的 vendor
// 语义默认上下文：默认 preset 读 registry，协议对与档案 pin 由同一 preset
// 记录派生（gemini 默认 native 档案、deepseek/glm 默认 openai 档案）。九家
// 之外的 provider 无默认档案，返回空上下文由后续 registry 词表门显式拒绝，
// 不回落 generic openai 族。
func vendorDefaultProtocolContext(providerCode string) protocolContext {
	preset := vendorDefaultPreset(providerCode)
	if preset == "" {
		return protocolContext{}
	}
	context, ok := protocolContextForPreset(preset)
	if !ok {
		return protocolContext{}
	}
	return context
}

// vendorDefaultPreset 是 vendorDefaultProtocolContext 同一批 vendor 行的 URL
// 维度：各 vendor 默认 connection preset 直接读 registry（唯一真源），不再
// 维护第二份 vendor switch；九家之外的 provider 返回空串。
func vendorDefaultPreset(providerCode string) string {
	return contracts.DefaultProtocolProfileForVendor(normalizeProviderToken(providerCode))
}

// vendorDefaultBaseURL 是草稿/探针链 OAuth 草稿缺省 base_url（供应商与上游
// 协议面重构设计 §1.1 default_base_url 表）：按 vendor 默认 preset 查 registry
// 注册根；九家之外的 provider 无 vendor preset，返回空串。
func vendorDefaultBaseURL(providerCode string) string {
	preset := vendorDefaultPreset(providerCode)
	if preset == "" {
		return ""
	}
	return contracts.PresetDefaultBaseURL(preset)
}
