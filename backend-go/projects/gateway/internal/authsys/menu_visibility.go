package authsys

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	businesssettings "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/settings"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

const (
	// menuVisibilitySettingKey 是 per-system-account 的菜单显隐偏好键，值
	// 只存隐藏 path 清单，不存完整菜单快照。
	menuVisibilitySettingKey    = "menuVisibility"
	maxMenuVisibilityEntries    = 200
	maxMenuVisibilityPathLength = 256

	menuVisibilityInvalidMessage    = "菜单可见性参数无效"
	menuVisibilityConflictMessage   = "菜单设置已在其他页面更新，请刷新后重试"
	menuVisibilityReadFailedMessage = "读取菜单设置失败"
	menuVisibilitySaveFailedMessage = "保存菜单设置失败"
)

// menuVisibilityValue 是 system_settings.menuVisibility 的 value JSON 形状：
// {"hidden":["/my-model-checks", ...]}。
type menuVisibilityValue struct {
	Hidden []string `json:"hidden"`
}

// menuVisibilityResponse 是读取与保存共用的响应体；updatedAt 只作为 CAS
// 令牌，前端不解析、不展示。
type menuVisibilityResponse struct {
	Customized bool     `json:"customized"`
	Hidden     []string `json:"hidden"`
	UpdatedAt  *string  `json:"updatedAt"`
}

// getMenuVisibility 读取当前 session 账户自己的菜单显隐偏好。无记录时返回
// customized=false 与空清单，由前端按内置默认清单渲染。
func (d *Deps) getMenuVisibility(w http.ResponseWriter, r *http.Request) {
	auth := AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	if d.Settings == nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, menuVisibilityReadFailedMessage, errors.New("auth menu visibility settings are not initialized"))
		return
	}
	setting, ok, err := d.Settings.GetSystem(r.Context(), auth.SystemAccountID, menuVisibilitySettingKey)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, menuVisibilityReadFailedMessage, err)
		return
	}
	if !ok {
		kernel.WriteOK(w, menuVisibilityResponse{Customized: false, Hidden: []string{}}, "")
		return
	}
	var stored menuVisibilityValue
	if err := json.Unmarshal([]byte(setting.ValueJSON), &stored); err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, menuVisibilityReadFailedMessage, err)
		return
	}
	hidden := stored.Hidden
	if hidden == nil {
		hidden = []string{}
	}
	updatedAt := setting.UpdatedAt
	kernel.WriteOK(w, menuVisibilityResponse{Customized: true, Hidden: hidden, UpdatedAt: &updatedAt}, "")
}

// putMenuVisibility 覆盖保存当前 session 账户自己的菜单隐藏清单。写入使用
// updated_at CAS：首次写入不带 expectedUpdatedAt，已有记录必须带上一次响应
// 的 updatedAt，冲突返回 409 由前端刷新后重试。
func (d *Deps) putMenuVisibility(w http.ResponseWriter, r *http.Request) {
	auth := AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	// auth 路由族的 RequireSessionForAuthRoutes 不挂全局初始改密门禁（必须
	// 允许 /me 读取与 /change-password 完成首改）；写接口按契约在 handler 内
	// 复刻 PATCH /auth/me 的 must_change_password 403。
	if auth.MustChangePassword {
		writeMustChange(w)
		return
	}
	body, ok := decodeMenuVisibilityPutBody(w, r)
	if !ok {
		return
	}
	hidden, valid := normalizeMenuVisibilityHidden(body.Hidden)
	if !valid {
		kernel.WriteBadRequest(w, menuVisibilityInvalidMessage)
		return
	}
	valueJSON, err := json.Marshal(menuVisibilityValue{Hidden: hidden})
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, menuVisibilitySaveFailedMessage, err)
		return
	}
	if d.Settings == nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, menuVisibilitySaveFailedMessage, errors.New("auth menu visibility settings are not initialized"))
		return
	}
	expectedUpdatedAt := ""
	if body.ExpectedUpdatedAt != nil {
		expectedUpdatedAt = *body.ExpectedUpdatedAt
	}
	setting, err := d.Settings.PutSystem(r.Context(), auth.SystemAccountID, menuVisibilitySettingKey, string(valueJSON), expectedUpdatedAt)
	if err != nil {
		if errors.Is(err, businesssettings.ErrCAS) {
			kernel.WriteError(w, http.StatusConflict, menuVisibilityConflictMessage)
			return
		}
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, menuVisibilitySaveFailedMessage, err)
		return
	}
	updatedAt := setting.UpdatedAt
	kernel.WriteOK(w, menuVisibilityResponse{Customized: true, Hidden: hidden, UpdatedAt: &updatedAt}, "")
}

// menuVisibilityPutBody 是 PUT 的严格解码结果。Hidden 用非指针接住原始数组，
// 由 decodeMenuVisibilityPutBody 区分「缺字段 / null」与「空数组」。
type menuVisibilityPutBody struct {
	Hidden            []string
	ExpectedUpdatedAt *string
}

// decodeMenuVisibilityPutBody 严格解码 {hidden: string[], expectedUpdatedAt?:
// string}：未知字段、缺 hidden、null、类型不符一律 400，统一错误文案。
func decodeMenuVisibilityPutBody(w http.ResponseWriter, r *http.Request) (menuVisibilityPutBody, bool) {
	var encoded json.RawMessage
	if !kernel.DecodeJSON(w, r, &encoded) {
		return menuVisibilityPutBody{}, false
	}
	var raw map[string]json.RawMessage
	if len(encoded) == 0 || json.Unmarshal(encoded, &raw) != nil || raw == nil {
		kernel.WriteBadRequest(w, menuVisibilityInvalidMessage)
		return menuVisibilityPutBody{}, false
	}
	for key := range raw {
		switch key {
		case "hidden", "expectedUpdatedAt":
		default:
			kernel.WriteBadRequest(w, menuVisibilityInvalidMessage)
			return menuVisibilityPutBody{}, false
		}
	}
	hiddenRaw, exists := raw["hidden"]
	if !exists {
		kernel.WriteBadRequest(w, menuVisibilityInvalidMessage)
		return menuVisibilityPutBody{}, false
	}
	var hidden []string
	if err := json.Unmarshal(hiddenRaw, &hidden); err != nil || hidden == nil {
		kernel.WriteBadRequest(w, menuVisibilityInvalidMessage)
		return menuVisibilityPutBody{}, false
	}
	body := menuVisibilityPutBody{Hidden: hidden}
	if expectedRaw, exists := raw["expectedUpdatedAt"]; exists {
		if strings.TrimSpace(string(expectedRaw)) == "null" {
			kernel.WriteBadRequest(w, menuVisibilityInvalidMessage)
			return menuVisibilityPutBody{}, false
		}
		var expected string
		if err := json.Unmarshal(expectedRaw, &expected); err != nil {
			kernel.WriteBadRequest(w, menuVisibilityInvalidMessage)
			return menuVisibilityPutBody{}, false
		}
		body.ExpectedUpdatedAt = &expected
	}
	return body, true
}

// normalizeMenuVisibilityHidden 按契约校验并去重（保留首次出现顺序）：
// 最多 200 项、每项非空、以 "/" 开头、长度不超过 256。
func normalizeMenuVisibilityHidden(hidden []string) ([]string, bool) {
	if len(hidden) > maxMenuVisibilityEntries {
		return nil, false
	}
	normalized := make([]string, 0, len(hidden))
	seen := make(map[string]struct{}, len(hidden))
	for _, path := range hidden {
		if path == "" || !strings.HasPrefix(path, "/") || utf16Length(path) > maxMenuVisibilityPathLength {
			return nil, false
		}
		if _, exists := seen[path]; exists {
			continue
		}
		seen[path] = struct{}{}
		normalized = append(normalized, path)
	}
	return normalized, true
}
