package accounts

// connector-options 投影路由 HTTP 契约测试（设计 §304 / 接口契约与权限矩阵）。
// 处理器不触达 Store：登录门按既有 handler 自查模式断言（未注入
// authsys.AuthContext 的请求 401「请先登录」，与会话中间件的 401 契约同一
// 文案）；会话中间件本身（token 解析/过期/限流）属 authsys 既有测试面，
// 不在本投影切片重复覆盖。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/businessauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckauth"
)

func connectorOptionsRequest(t *testing.T, domain string, auth *authsys.AuthContext) *httptest.ResponseRecorder {
	t.Helper()
	target := "/__aisys__/api/accounts/connector-options"
	if domain != "" {
		target += "?domain=" + domain
	}
	request := httptest.NewRequest(http.MethodGet, target, nil)
	if auth != nil {
		request = request.WithContext(authsys.WithAuthContext(request.Context(), auth))
	}
	recorder := httptest.NewRecorder()
	d := &Deps{}
	d.connectorOptions(recorder, request)
	return recorder
}

func decodeConnectorOptionsEnvelope(t *testing.T, recorder *httptest.ResponseRecorder) []map[string]any {
	t.Helper()
	var envelope struct {
		Data    []map[string]any `json:"data"`
		Message string           `json:"message"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("响应不是合法 JSON 信封：%v（body=%s）", err, recorder.Body.String())
	}
	return envelope.Data
}

func connectorIDs(items []map[string]any) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		id, _ := item["connectorId"].(string)
		ids = append(ids, id)
	}
	return ids
}

var connectorOptionsUserAuth = &authsys.AuthContext{SystemAccountID: "su_user", Username: "user", Role: "user"}

// TestConnectorOptionsRequiresLogin 未登录（无 auth 上下文）401「请先登录」。
func TestConnectorOptionsRequiresLogin(t *testing.T) {
	recorder := connectorOptionsRequest(t, contracts.DomainChat, nil)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("未登录状态码 = %d, want 401", recorder.Code)
	}
	var payload map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("401 响应不是 JSON：%v", err)
	}
	if payload["message"] != "请先登录" {
		t.Fatalf("401 文案 = %q, want 请先登录", payload["message"])
	}
}

// TestConnectorOptionsRejectsUnknownDomain 未知/缺失 domain 400，不静默退化
// 为全量清单。
func TestConnectorOptionsRejectsUnknownDomain(t *testing.T) {
	for _, domain := range []string{"agent", "chatting", ""} {
		recorder := connectorOptionsRequest(t, domain, connectorOptionsUserAuth)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("domain=%q 状态码 = %d, want 400", domain, recorder.Code)
		}
	}
}

// TestConnectorOptionsChatDomainProjection chat 域：登录用户可读、连接器数
// 18、API Key/OAuth 行不混淆、modes 非空、载荷键集固定且不含内部字段。
func TestConnectorOptionsChatDomainProjection(t *testing.T) {
	recorder := connectorOptionsRequest(t, contracts.DomainChat, connectorOptionsUserAuth)
	if recorder.Code != http.StatusOK {
		t.Fatalf("chat 域状态码 = %d, want 200（body=%s）", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("Cache-Control") == "" {
		t.Fatalf("chat 域响应缺少 no-store 头")
	}
	items := decodeConnectorOptionsEnvelope(t, recorder)
	if len(items) != 18 {
		t.Fatalf("chat 域连接器数 = %d, want 18（%v）", len(items), connectorIDs(items))
	}
	// 同一 vendor 的 API Key/OAuth 行不可混淆：gpt 两行并列且 ID 不同。
	ids := connectorIDs(items)
	for _, want := range []string{"gpt.api_key.gpt_openai_v1", "gpt.oauth.gpt_openai_v1"} {
		if !slices.Contains(ids, want) {
			t.Fatalf("chat 域缺少连接器 %s（%v）", want, ids)
		}
	}
	// 五域连接器不得混入 chat 域清单。
	for _, forbidden := range []string{"minimax.api_key.minimax_media", "volcengine.api_key.volcengine_openspeech"} {
		if slices.Contains(ids, forbidden) {
			t.Fatalf("chat 域不应包含纯媒体连接器 %s", forbidden)
		}
	}
	for _, item := range items {
		modes, _ := item["endpointModeCombos"].([]any)
		if len(modes) == 0 {
			t.Fatalf("connectorId=%v: chat 域 modes 为空", item["connectorId"])
		}
		defaults, _ := item["defaultSupportedModels"].([]any)
		for _, entry := range defaults {
			object, _ := entry.(map[string]any)
			if object["matchMode"] != contracts.ConnectorModelMatchModeExact {
				t.Fatalf("connectorId=%v: 默认项 matchMode=%v, want exact", item["connectorId"], object["matchMode"])
			}
		}
	}
	assertConnectorOptionsFixedShape(t, recorder.Body.String())
}

// TestConnectorOptionsFiveDomainsHaveNoModes 五域：端点组合显式空数组、
// 成员与默认矩阵按域过滤。
func TestConnectorOptionsFiveDomainsHaveNoModes(t *testing.T) {
	cases := []struct {
		domain      string
		wantCount   int
		mustContain string
	}{
		{domain: contracts.DomainVideo, wantCount: 11, mustContain: "minimax.api_key.minimax_media"},
		{domain: contracts.DomainAudio, wantCount: 10, mustContain: "volcengine.api_key.volcengine_openspeech"},
		{domain: contracts.DomainImage, wantCount: 3, mustContain: "xai.api_key.xai_openai_v1"},
		{domain: contracts.DomainEmbedding, wantCount: 2, mustContain: "qwen.api_key.qwen_dashscope"},
		{domain: contracts.DomainRerank, wantCount: 1, mustContain: "qwen.api_key.qwen_dashscope"},
	}
	for _, testCase := range cases {
		recorder := connectorOptionsRequest(t, testCase.domain, connectorOptionsUserAuth)
		if recorder.Code != http.StatusOK {
			t.Fatalf("domain=%s 状态码 = %d, want 200", testCase.domain, recorder.Code)
		}
		items := decodeConnectorOptionsEnvelope(t, recorder)
		ids := connectorIDs(items)
		if len(items) != testCase.wantCount {
			t.Fatalf("domain=%s 连接器数 = %d, want %d（%v）", testCase.domain, len(items), testCase.wantCount, ids)
		}
		if !slices.Contains(ids, testCase.mustContain) {
			t.Fatalf("domain=%s 缺少连接器 %s（%v）", testCase.domain, testCase.mustContain, ids)
		}
		for _, item := range items {
			modes, ok := item["endpointModeCombos"].([]any)
			if !ok || modes == nil || len(modes) != 0 {
				t.Fatalf("domain=%s connectorId=%v: 五域 modes 必须是空数组（%v）", testCase.domain, item["connectorId"], item["endpointModeCombos"])
			}
		}
	}
}

// TestConnectorOptionsResponseStableOrder 去重稳定排序：两次调用响应逐字节
// 一致，connectorId 无重复。
func TestConnectorOptionsResponseStableOrder(t *testing.T) {
	first := connectorOptionsRequest(t, contracts.DomainAudio, connectorOptionsUserAuth)
	second := connectorOptionsRequest(t, contracts.DomainAudio, connectorOptionsUserAuth)
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("状态码 = %d / %d, want 200/200", first.Code, second.Code)
	}
	if first.Body.String() != second.Body.String() {
		t.Fatalf("两次响应不一致（稳定排序破坏）")
	}
	ids := connectorIDs(decodeConnectorOptionsEnvelope(t, first))
	sorted := append([]string(nil), ids...)
	slices.Sort(sorted)
	for index := 1; index < len(sorted); index++ {
		if sorted[index] == sorted[index-1] {
			t.Fatalf("connectorId 重复：%v", sorted)
		}
	}
	assertConnectorOptionsFixedShape(t, first.Body.String())
}

// assertConnectorOptionsFixedShape 断言载荷每项固定字段集合：P2a 十字段 + 复审
// 补入的 vendorCode/accountType/oauthType/protocolSurfaceCode 四个身份字段 +
// T254 补入的 providerProtocolProfileId（过渡期档案身份），且无内部注册表字段
// （词表/操作模板/base 后缀/凭据 schema 键/URL builder/协议面/认证策略）。
func assertConnectorOptionsFixedShape(t *testing.T, body string) {
	t.Helper()
	wantKeys := []string{
		"connectorId", "displayName", "domains", "vendorCode", "driverCode",
		"accountType", "oauthType", "protocolProfileId", "providerProtocolProfileId",
		"defaultProtocolProfile", "protocolSurfaceCode", "credentialFields",
		"defaultBaseUrl", "oauth", "defaultSupportedModels", "endpointModeCombos",
	}
	var envelope struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil {
		t.Fatalf("响应不是合法 JSON 信封：%v", err)
	}
	for index, item := range envelope.Data {
		if len(item) != len(wantKeys) {
			t.Fatalf("item %d 键数 = %d, want %d（%v）", index, len(item), len(wantKeys), item)
		}
		for _, key := range wantKeys {
			if _, ok := item[key]; !ok {
				t.Fatalf("item %d 缺少固定键 %q", index, key)
			}
		}
		fields, _ := item["credentialFields"].([]any)
		if len(fields) == 0 {
			t.Fatalf("item %d credentialFields 为空", index)
		}
		for _, raw := range fields {
			field, _ := raw.(map[string]any)
			if label, _ := field["label"].(string); label == "" {
				t.Fatalf("item %d 凭据字段标签为空：%v", index, field)
			}
		}
	}
	for _, leak := range []string{"vocabulary", "operationTemplates", "allowedBasePathSuffixes", "credentialSchema", "urlBuilderKey", "authStrategyKey"} {
		if strings.Contains(body, leak) {
			t.Fatalf("投影响应泄漏内部注册表字段：%q", leak)
		}
	}
}

// connectorOptionsAuthPort 是会话中间件的桩端口：任意 Bearer token 都解析成
// 普通登录用户。用例只验证路由挂载/权限门/字面量优先级，不覆盖 token 语义。
type connectorOptionsAuthPort struct{ businessauth.Port }

func (connectorOptionsAuthPort) Authenticate(context.Context, string, bool, bool) (modelcheckauth.Actor, error) {
	return modelcheckauth.Actor{
		SystemAccountID: "su_user", Username: "user", DisplayName: "User",
		Role: "user", SessionID: "sess-connector-options",
	}, nil
}

// TestConnectorOptionsMountedRoutePrecedence 通过真实 kernel 路由与
// RequireSession 中间件断言三件事：
//   - 未登录 401「请先登录」（路由确实挂载在登录门后）；
//   - 普通用户（role=user）?domain=chat 得 200 + 18 项（管理面/个人面共用）；
//   - 缺 domain 得 400「连接器域参数无效」，而不是被 GET /accounts/{id}
//     吞成 404「账户不存在」（ServeMux 字面量优先，不依赖注册顺序）。
func TestConnectorOptionsMountedRoutePrecedence(t *testing.T) {
	k := kernel.New(kernel.Options{CompressionDisabled: true})
	auth := &authsys.Deps{Port: connectorOptionsAuthPort{}}
	d := &Deps{Auth: auth}
	d.mountConnectorOptionsRoute(k, "/__aisys__/api")
	// 模拟 /accounts/{id} 兜底：若字面量路由没有优先命中，请求会落到这里。
	k.RegisterFunc("GET /__aisys__/api/accounts/{id}", func(w http.ResponseWriter, r *http.Request) {
		kernel.WriteError(w, http.StatusNotFound, "账户不存在")
	})
	server := httptest.NewServer(k.Handler())
	t.Cleanup(server.Close)

	do := func(t *testing.T, path string, authenticated bool) (int, string) {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if authenticated {
			// 会话令牌走 Cookie（Authorization 只接受 juhe_tmp_ 临时令牌）；
			// 这里验证的是普通登录用户可读投影，不是临时令牌通道。
			request.Header.Set("Cookie", authsys.SessionCookieName+"=connector-options-test-session")
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, string(body)
	}

	status, body := do(t, "/__aisys__/api/accounts/connector-options?domain=chat", false)
	if status != http.StatusUnauthorized || !strings.Contains(body, "请先登录") {
		t.Fatalf("未登录 = %d %s, want 401 请先登录", status, body)
	}

	status, body = do(t, "/__aisys__/api/accounts/connector-options?domain=chat", true)
	if status != http.StatusOK {
		t.Fatalf("普通用户 chat = %d %s, want 200", status, body)
	}
	var envelope struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil {
		t.Fatalf("200 响应不是合法 JSON 信封：%v", err)
	}
	if len(envelope.Data) != 18 {
		t.Fatalf("普通用户 chat 连接器数 = %d, want 18", len(envelope.Data))
	}

	status, body = do(t, "/__aisys__/api/accounts/connector-options", true)
	if status != http.StatusBadRequest || !strings.Contains(body, "连接器域参数无效") {
		t.Fatalf("缺 domain = %d %s, want 400 连接器域参数无效（不得落入 {id} 404）", status, body)
	}
	if strings.Contains(body, "账户不存在") {
		t.Fatalf("connector-options 被 /accounts/{id} 路由吞掉：%s", body)
	}
}
