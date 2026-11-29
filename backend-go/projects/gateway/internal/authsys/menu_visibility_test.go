package authsys

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	businesssettings "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/settings"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// menuVisibilityFakeSettings 实现 SystemSettingReader，并按真实 Store 的
// updated_at CAS 语义模拟首次插入与后续更新（单账户维度足够覆盖本文件场景）。
type menuVisibilityFakeSettings struct {
	values       map[string]businesssettings.Setting
	getErr       error
	putErr       error
	writes       int
	lastExpected string
	lastValue    string
}

func newMenuVisibilityFakeSettings() *menuVisibilityFakeSettings {
	return &menuVisibilityFakeSettings{values: map[string]businesssettings.Setting{}}
}

func menuVisibilityFakeKey(accountID, key string) string { return accountID + "\x00" + key }

func (s *menuVisibilityFakeSettings) GetSystem(_ context.Context, accountID, key string) (businesssettings.Setting, bool, error) {
	if s.getErr != nil {
		return businesssettings.Setting{}, false, s.getErr
	}
	setting, ok := s.values[menuVisibilityFakeKey(accountID, key)]
	return setting, ok, nil
}

func (s *menuVisibilityFakeSettings) PutSystem(_ context.Context, accountID, key, valueJSON, expectedUpdatedAt string) (businesssettings.Setting, error) {
	s.lastExpected = expectedUpdatedAt
	s.lastValue = valueJSON
	if s.putErr != nil {
		return businesssettings.Setting{}, s.putErr
	}
	current, exists := s.values[menuVisibilityFakeKey(accountID, key)]
	switch {
	case expectedUpdatedAt == "" && exists:
		return businesssettings.Setting{}, businesssettings.ErrCAS
	case expectedUpdatedAt != "" && (!exists || current.UpdatedAt != expectedUpdatedAt):
		return businesssettings.Setting{}, businesssettings.ErrCAS
	}
	s.writes++
	setting := businesssettings.Setting{
		Key: key, ValueJSON: valueJSON,
		UpdatedAt: fmt.Sprintf("2026-11-29T12:00:%02dZ", s.writes),
	}
	s.values[menuVisibilityFakeKey(accountID, key)] = setting
	return setting, nil
}

var _ SystemSettingReader = (*menuVisibilityFakeSettings)(nil)

func menuVisibilityTestAuth() *AuthContext {
	return &AuthContext{
		SystemAccountID: "menu-account", Username: "menu-user",
		Role: "user", SessionID: "menu-session",
	}
}

func callMenuVisibilityHandler(t *testing.T, deps *Deps, method, body string, auth *AuthContext) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	request := wlJSONRequest(method, "/__aisys__/api/auth/menu-visibility", body)
	if auth != nil {
		request = request.WithContext(WithAuthContext(request.Context(), auth))
	}
	recorder := httptest.NewRecorder()
	switch method {
	case http.MethodGet:
		deps.getMenuVisibility(recorder, request)
	case http.MethodPut:
		deps.putMenuVisibility(recorder, request)
	default:
		t.Fatalf("不支持的 method: %s", method)
	}
	var payload map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("响应不是 JSON: %v body=%s", err, recorder.Body.String())
	}
	return recorder, payload
}

func menuVisibilityData(t *testing.T, payload map[string]any) map[string]any {
	t.Helper()
	data, ok := payload["data"].(map[string]any)
	if !ok {
		t.Fatalf("响应缺少 data: %v", payload)
	}
	return data
}

func menuVisibilityHidden(t *testing.T, data map[string]any) []string {
	t.Helper()
	raw, ok := data["hidden"].([]any)
	if !ok {
		t.Fatalf("hidden 不是数组: %v", data["hidden"])
	}
	hidden := make([]string, 0, len(raw))
	for _, item := range raw {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("hidden 项不是字符串: %v", item)
		}
		hidden = append(hidden, text)
	}
	return hidden
}

func callMenuVisibilityWithFailureReason(t *testing.T, handler http.HandlerFunc, request *http.Request) (*httptest.ResponseRecorder, string) {
	t.Helper()
	var captured *kernel.RequestContext
	recorder := httptest.NewRecorder()
	wrapped := kernel.RequestContextMiddleware(0)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = kernel.Context(r)
		handler(w, r)
	}))
	wrapped.ServeHTTP(recorder, request)
	if captured == nil {
		return recorder, ""
	}
	return recorder, captured.FailureReason()
}

func TestMenuVisibilityGetDefaultsWithoutRecord(t *testing.T) {
	deps := &Deps{Settings: newMenuVisibilityFakeSettings()}
	recorder, payload := callMenuVisibilityHandler(t, deps, http.MethodGet, "", menuVisibilityTestAuth())
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	data := menuVisibilityData(t, payload)
	if data["customized"] != false {
		t.Fatalf("customized=%v", data["customized"])
	}
	if hidden := menuVisibilityHidden(t, data); len(hidden) != 0 {
		t.Fatalf("hidden=%v", hidden)
	}
	if data["updatedAt"] != nil {
		t.Fatalf("updatedAt=%v", data["updatedAt"])
	}
}

func TestMenuVisibilityPutThenGet(t *testing.T) {
	settings := newMenuVisibilityFakeSettings()
	deps := &Deps{Settings: settings}
	auth := menuVisibilityTestAuth()

	recorder, payload := callMenuVisibilityHandler(t, deps, http.MethodPut, `{"hidden":["/my-model-checks","/my-security-policies","/my-model-checks"]}`, auth)
	if recorder.Code != http.StatusOK {
		t.Fatalf("首次保存 status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	data := menuVisibilityData(t, payload)
	if data["customized"] != true {
		t.Fatalf("customized=%v", data["customized"])
	}
	wantHidden := []string{"/my-model-checks", "/my-security-policies"}
	if got := menuVisibilityHidden(t, data); !reflect.DeepEqual(got, wantHidden) {
		t.Fatalf("hidden=%v want=%v", got, wantHidden)
	}
	firstUpdatedAt, ok := data["updatedAt"].(string)
	if !ok || firstUpdatedAt == "" {
		t.Fatalf("updatedAt=%v", data["updatedAt"])
	}
	if settings.lastExpected != "" {
		t.Fatalf("首次写入不得带 expectedUpdatedAt: %q", settings.lastExpected)
	}
	var stored menuVisibilityValue
	if err := json.Unmarshal([]byte(settings.lastValue), &stored); err != nil {
		t.Fatalf("存储值不是合法 JSON: %v", err)
	}
	if !reflect.DeepEqual(stored.Hidden, wantHidden) {
		t.Fatalf("存储 hidden=%v want=%v", stored.Hidden, wantHidden)
	}

	recorder, payload = callMenuVisibilityHandler(t, deps, http.MethodGet, "", auth)
	if recorder.Code != http.StatusOK {
		t.Fatalf("回读 status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	data = menuVisibilityData(t, payload)
	if data["customized"] != true || data["updatedAt"] != firstUpdatedAt {
		t.Fatalf("回读 data=%v", data)
	}
	if got := menuVisibilityHidden(t, data); !reflect.DeepEqual(got, wantHidden) {
		t.Fatalf("回读 hidden=%v want=%v", got, wantHidden)
	}

	recorder, payload = callMenuVisibilityHandler(t, deps, http.MethodPut, fmt.Sprintf(`{"hidden":[],"expectedUpdatedAt":%q}`, firstUpdatedAt), auth)
	if recorder.Code != http.StatusOK {
		t.Fatalf("带 CAS 更新 status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	data = menuVisibilityData(t, payload)
	if settings.lastExpected != firstUpdatedAt {
		t.Fatalf("expectedUpdatedAt 未透传: %q", settings.lastExpected)
	}
	if data["customized"] != true || len(menuVisibilityHidden(t, data)) != 0 {
		t.Fatalf("空清单保存 data=%v", data)
	}
	if data["updatedAt"] == firstUpdatedAt {
		t.Fatalf("第二次写入 updatedAt 必须变化: %q", data["updatedAt"])
	}
}

func TestMenuVisibilityPutRejectsInvalidPayloads(t *testing.T) {
	tooLongPath := "/" + strings.Repeat("a", maxMenuVisibilityPathLength)
	tooMany := make([]string, 0, maxMenuVisibilityEntries+1)
	for index := 0; index <= maxMenuVisibilityEntries; index++ {
		tooMany = append(tooMany, fmt.Sprintf(`"/p%d"`, index))
	}
	cases := []struct {
		name string
		body string
	}{
		{name: "缺 hidden", body: `{}`},
		{name: "hidden 为 null", body: `{"hidden":null}`},
		{name: "hidden 非数组", body: `{"hidden":"/a"}`},
		{name: "未知字段", body: `{"hidden":[],"accountId":"other"}`},
		{name: "空项", body: `{"hidden":[""]}`},
		{name: "不以斜杠开头", body: `{"hidden":["my-model-checks"]}`},
		{name: "超长项", body: `{"hidden":["` + tooLongPath + `"]}`},
		{name: "超过 200 项", body: `{"hidden":[` + strings.Join(tooMany, ",") + `]}`},
		{name: "expectedUpdatedAt 类型错误", body: `{"hidden":[],"expectedUpdatedAt":1}`},
		{name: "expectedUpdatedAt 为 null", body: `{"hidden":[],"expectedUpdatedAt":null}`},
		{name: "请求体不是对象", body: `[]`},
		{name: "请求体为空", body: ``},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			settings := newMenuVisibilityFakeSettings()
			deps := &Deps{Settings: settings}
			recorder, payload := callMenuVisibilityHandler(t, deps, http.MethodPut, test.body, menuVisibilityTestAuth())
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			if payload["message"] != menuVisibilityInvalidMessage {
				t.Fatalf("message=%v", payload["message"])
			}
			if settings.writes != 0 || settings.lastExpected != "" {
				t.Fatalf("非法载荷不得写入: writes=%d expected=%q", settings.writes, settings.lastExpected)
			}
		})
	}
}

func TestMenuVisibilityPutCASConflict(t *testing.T) {
	settings := newMenuVisibilityFakeSettings()
	deps := &Deps{Settings: settings}
	auth := menuVisibilityTestAuth()

	recorder, payload := callMenuVisibilityHandler(t, deps, http.MethodPut, `{"hidden":["/a"]}`, auth)
	if recorder.Code != http.StatusOK {
		t.Fatalf("首次保存 status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	firstUpdatedAt := menuVisibilityData(t, payload)["updatedAt"].(string)

	recorder, payload = callMenuVisibilityHandler(t, deps, http.MethodPut, `{"hidden":["/b"]}`, auth)
	if recorder.Code != http.StatusConflict || payload["message"] != menuVisibilityConflictMessage {
		t.Fatalf("无 expected 覆盖已有记录: %d %v", recorder.Code, payload)
	}
	recorder, payload = callMenuVisibilityHandler(t, deps, http.MethodPut, `{"hidden":["/b"],"expectedUpdatedAt":"stale"}`, auth)
	if recorder.Code != http.StatusConflict || payload["message"] != menuVisibilityConflictMessage {
		t.Fatalf("过期 expected: %d %v", recorder.Code, payload)
	}
	if settings.writes != 1 {
		t.Fatalf("CAS 冲突不得写入: writes=%d", settings.writes)
	}
	_, payload = callMenuVisibilityHandler(t, deps, http.MethodGet, "", auth)
	if got := menuVisibilityHidden(t, menuVisibilityData(t, payload)); !reflect.DeepEqual(got, []string{"/a"}) {
		t.Fatalf("CAS 冲突后存储被改写: %v", got)
	}

	recorder, payload = callMenuVisibilityHandler(t, deps, http.MethodPut, fmt.Sprintf(`{"hidden":["/b"],"expectedUpdatedAt":%q}`, firstUpdatedAt), auth)
	if recorder.Code != http.StatusOK {
		t.Fatalf("最新 expected 保存 status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if settings.writes != 2 {
		t.Fatalf("成功写入次数=%d", settings.writes)
	}
}

func TestMenuVisibilityStorageErrors(t *testing.T) {
	t.Run("读取失败返回 500", func(t *testing.T) {
		settings := newMenuVisibilityFakeSettings()
		settings.getErr = errors.New("db down")
		deps := &Deps{Settings: settings}
		recorder, payload := callMenuVisibilityHandler(t, deps, http.MethodGet, "", menuVisibilityTestAuth())
		if recorder.Code != http.StatusInternalServerError || payload["message"] != menuVisibilityReadFailedMessage {
			t.Fatalf("status=%d payload=%v", recorder.Code, payload)
		}
	})
	t.Run("保存失败返回 500 并保留根因", func(t *testing.T) {
		settings := newMenuVisibilityFakeSettings()
		settings.putErr = errors.New("write down")
		deps := &Deps{Settings: settings}
		request := wlJSONRequest(http.MethodPut, "/__aisys__/api/auth/menu-visibility", `{"hidden":["/a"]}`)
		request = request.WithContext(WithAuthContext(request.Context(), menuVisibilityTestAuth()))
		recorder, reason := callMenuVisibilityWithFailureReason(t, deps.putMenuVisibility, request)
		var payload map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("响应不是 JSON: %v", err)
		}
		if recorder.Code != http.StatusInternalServerError || payload["message"] != menuVisibilitySaveFailedMessage {
			t.Fatalf("status=%d payload=%v", recorder.Code, payload)
		}
		if !strings.Contains(reason, "write down") {
			t.Fatalf("failureReason=%q", reason)
		}
	})
	t.Run("已存值无法解析返回 500 并保留原始错误", func(t *testing.T) {
		settings := newMenuVisibilityFakeSettings()
		settings.values[menuVisibilityFakeKey("menu-account", menuVisibilitySettingKey)] = businesssettings.Setting{
			Key: menuVisibilitySettingKey, ValueJSON: `{"hidden":`, UpdatedAt: "2026-11-29T12:00:00Z",
		}
		deps := &Deps{Settings: settings}
		request := httptest.NewRequest(http.MethodGet, "/__aisys__/api/auth/menu-visibility", nil)
		request = request.WithContext(WithAuthContext(request.Context(), menuVisibilityTestAuth()))
		recorder, reason := callMenuVisibilityWithFailureReason(t, deps.getMenuVisibility, request)
		var payload map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("响应不是 JSON: %v", err)
		}
		if recorder.Code != http.StatusInternalServerError || payload["message"] != menuVisibilityReadFailedMessage {
			t.Fatalf("status=%d payload=%v", recorder.Code, payload)
		}
		if !strings.Contains(reason, "unexpected end of JSON input") {
			t.Fatalf("failureReason=%q", reason)
		}
	})
}

func TestMenuVisibilityRoutesRequireSession(t *testing.T) {
	deps := &Deps{Settings: newMenuVisibilityFakeSettings()}
	k := kernel.New(kernel.Options{})
	deps.MountAuth(k, "lax", false)
	handler := k.Handler()
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		body := ""
		if method == http.MethodPut {
			body = `{"hidden":[]}`
		}
		request := wlJSONRequest(method, "/__aisys__/api/auth/menu-visibility", body)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("%s status=%d body=%s", method, recorder.Code, recorder.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("响应不是 JSON: %v", err)
		}
		if payload["message"] != "请先登录" {
			t.Fatalf("%s message=%v", method, payload["message"])
		}
	}
}

func TestMenuVisibilityMustChangePasswordGate(t *testing.T) {
	deps := &Deps{Settings: newMenuVisibilityFakeSettings()}
	auth := menuVisibilityTestAuth()
	auth.MustChangePassword = true

	recorder, payload := callMenuVisibilityHandler(t, deps, http.MethodGet, "", auth)
	if recorder.Code != http.StatusOK {
		t.Fatalf("初始密码未修改允许读取: %d %v", recorder.Code, payload)
	}
	recorder, payload = callMenuVisibilityHandler(t, deps, http.MethodPut, `{"hidden":[]}`, auth)
	if recorder.Code != http.StatusForbidden || payload["code"] != "must_change_password" {
		t.Fatalf("写接口必须拒绝初始密码未修改: %d %v", recorder.Code, payload)
	}
}
