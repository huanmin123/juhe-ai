package modelcheckowner

import (
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprofile"
)

// businessCheckProfile resolves the probe protocol profile from the
// de-provider account identity: accounts.connection_driver_code（revision 45
// 起 vendor_code 列已删，CHECK 曾强制两者恒等）plus the preset of the
// account's health-check connection. The returned string is the catalog
// profile ID that downstream consumers keep seeing.
//
// preset → profile ID 唯一映射在 shared/contracts registry（T254）；本包只
// 按目录做 (vendor, profile) 最终命中。registry 能映射但目录未登记的 preset
// （媒体 preset 等）与登记外的组合一样 fail closed。
func businessCheckProfile(vendorCode, preset string) (modelcheckprofile.ProtocolProfile, string, bool) {
	profileID, ok := contracts.PresetProfileID(strings.TrimSpace(preset))
	if !ok {
		return modelcheckprofile.ProtocolProfile{}, "", false
	}
	profile, ok := modelcheckprofile.Find(vendorCode, profileID)
	if !ok {
		return modelcheckprofile.ProtocolProfile{}, "", false
	}
	return profile, profileID, true
}

// businessCheckProfileForMode 在 businessCheckProfile 的 preset→档案映射之上，
// 用账户健康检查形态选定同一档案内的协议行（xAI 的 Chat Completions /
// Responses 共用 profile_xai_openai_v1）。目录只为部分供应商按协议分行；
// 未分行的 provider 回退 businessCheckProfile 旧行为（如 GLM Responses 面
// 仍用 chat 档案做跨协议一致性探测）。非可检查形态同样回退，最终由调用方
// 的形态校验拒绝。
func businessCheckProfileForMode(vendorCode, preset, endpointMode string) (modelcheckprofile.ProtocolProfile, string, bool) {
	profileID, ok := contracts.PresetProfileID(strings.TrimSpace(preset))
	if !ok {
		return modelcheckprofile.ProtocolProfile{}, "", false
	}
	if mode := strings.TrimSpace(endpointMode); mode != "" {
		if profile, ok := modelcheckprofile.FindForEndpointMode(vendorCode, profileID, mode); ok {
			return profile, profileID, true
		}
	}
	profile, ok := modelcheckprofile.Find(vendorCode, profileID)
	if !ok {
		return modelcheckprofile.ProtocolProfile{}, "", false
	}
	return profile, profileID, true
}
