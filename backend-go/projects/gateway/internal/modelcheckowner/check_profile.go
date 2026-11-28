package modelcheckowner

import (
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprofile"
)

// businessCheckProfile resolves the probe protocol profile from the
// de-provider account identity: accounts.vendor_code plus the preset of the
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
