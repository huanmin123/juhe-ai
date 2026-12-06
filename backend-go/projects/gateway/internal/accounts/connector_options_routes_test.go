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
// 13（OAuth/账户类型维度退场后每个 driver×preset 仅一行）、modes 非空、
// 载荷键集固定且不含内部字段。
func TestConnectorOptionsChatDomainProjection(t *testing.T) {
	recorder := connectorOptionsRequest(t, contracts.DomainChat, connectorOptionsUserAuth)
	if recorder.Code != http.StatusOK {
		t.Fatalf("chat 域状态码 = %d, want 200（body=%s）", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("Cache-Control") == "" {
		t.Fatalf("chat 域响应缺少 no-store 头")
	}
	items := decodeConnectorOptionsEnvelope(t, recorder)
	if len(items) != 21 {
		t.Fatalf("chat 域连接器数 = %d, want 21（%v）", len(items), connectorIDs(items))
	}
	// connectorId = driver.preset（账户类型维度退场后不再有类型分段）。
	ids := connectorIDs(items)
	for _, want := range []string{"gpt.gpt_openai_v1", "moonshot.moonshot_openai_v1"} {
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
		if _, present := item["domainProtocol"]; present {
			t.Fatalf("connectorId=%v: chat 域不得携带 domainProtocol", item["connectorId"])
		}
		defaults, _ := item["defaultSupportedModels"].([]any)
		for _, entry := range defaults {
			object, _ := entry.(map[string]any)
			if object["matchMode"] != contracts.ConnectorModelMatchModeExact {
				t.Fatalf("connectorId=%v: 默认项 matchMode=%v, want exact", item["connectorId"], object["matchMode"])
			}
		}
	}
	assertConnectorOptionsFixedShape(t, contracts.DomainChat, recorder.Body.String())
}

// TestConnectorOptionsFiveDomainsHaveNoModes 五域：端点组合显式空数组、
// 成员与默认矩阵按域过滤；每项携带该档案在此域的上游协议 domainProtocol。
func TestConnectorOptionsFiveDomainsHaveNoModes(t *testing.T) {
	cases := []struct {
		domain        string
		wantCount     int
		mustContain   string
		wantCode      string
		wantCodeCount int
	}{
		{domain: contracts.DomainVideo, wantCount: 8, mustContain: "minimax.minimax_media", wantCode: "minimax_hailuo", wantCodeCount: 7},
		{domain: contracts.DomainAudio, wantCount: 7, mustContain: "volcengine.volcengine_openspeech", wantCode: "volcengine_speech", wantCodeCount: 6},
		{domain: contracts.DomainImage, wantCount: 4, mustContain: "xai.xai_openai_v1", wantCode: "openai_images", wantCodeCount: 1},
		{domain: contracts.DomainEmbedding, wantCount: 3, mustContain: "qwen.qwen_dashscope", wantCode: "openai_embeddings", wantCodeCount: 1},
		{domain: contracts.DomainRerank, wantCount: 2, mustContain: "qwen.qwen_dashscope", wantCode: "qwen_text_rerank", wantCodeCount: 2},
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
		codeSet := map[string]bool{}
		for _, item := range items {
			modes, ok := item["endpointModeCombos"].([]any)
			if !ok || modes == nil || len(modes) != 0 {
				t.Fatalf("domain=%s connectorId=%v: 五域 modes 必须是空数组（%v）", testCase.domain, item["connectorId"], item["endpointModeCombos"])
			}
			protocol, ok := item["domainProtocol"].(map[string]any)
			if !ok || len(protocol) != 2 {
				t.Fatalf("domain=%s connectorId=%v: domainProtocol 必须是 {code,label} 两键对象（%v）",
					testCase.domain, item["connectorId"], item["domainProtocol"])
			}
			code, _ := protocol["code"].(string)
			label, _ := protocol["label"].(string)
			if code == "" || label == "" {
				t.Fatalf("domain=%s connectorId=%v: domainProtocol code/label 为空（%v）", testCase.domain, item["connectorId"], protocol)
			}
			codeSet[code] = true
			if item["connectorId"] == testCase.mustContain && code != testCase.wantCode {
				t.Fatalf("domain=%s connectorId=%s: domainProtocol.code = %q, want %q",
					testCase.domain, testCase.mustContain, code, testCase.wantCode)
			}
		}
		if len(codeSet) != testCase.wantCodeCount {
			t.Fatalf("domain=%s 协议 code 去重计数 = %d, want %d（%v）",
				testCase.domain, len(codeSet), testCase.wantCodeCount, codeSet)
		}
		assertConnectorOptionsFixedShape(t, testCase.domain, recorder.Body.String())
	}
}

// TestConnectorOptionsDefaultBaseURLByDomain 锁定 defaultBaseUrl 按能力域投影
//（2026-12-06 用户裁决废除 qwen_dashscope 的 R6 origin 特例）：chat/embedding
// 档 = compatible-mode 版本根，video/audio/rerank 档 = api/v1 版本根；非 qwen
// 连接器各域均同 preset 级值。
func TestConnectorOptionsDefaultBaseURLByDomain(t *testing.T) {
	cases := []struct {
		domain            string
		qwenBaseURL       string
		referenceID       string
		referenceBaseURL  string
	}{
		{domain: contracts.DomainChat, qwenBaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1",
			referenceID: "gpt.gpt_openai_v1", referenceBaseURL: "https://api.openai.com/v1"},
		{domain: contracts.DomainVideo, qwenBaseURL: "https://dashscope.aliyuncs.com/api/v1",
			referenceID: "minimax.minimax_media", referenceBaseURL: "https://api.minimax.chat/v1"},
	}
	for _, testCase := range cases {
		items := decodeConnectorOptionsEnvelope(t, connectorOptionsRequest(t, testCase.domain, connectorOptionsUserAuth))
		byID := map[string]string{}
		for _, item := range items {
			id, _ := item["connectorId"].(string)
			baseURL, _ := item["defaultBaseUrl"].(string)
			byID[id] = baseURL
		}
		if got := byID["qwen.qwen_dashscope"]; got != testCase.qwenBaseURL {
			t.Fatalf("domain=%s qwen.qwen_dashscope defaultBaseUrl = %q, want %q", testCase.domain, got, testCase.qwenBaseURL)
		}
		if got := byID[testCase.referenceID]; got != testCase.referenceBaseURL {
			t.Fatalf("domain=%s %s defaultBaseUrl = %q, want %q（非 qwen 同 preset 级值）", testCase.domain, testCase.referenceID, got, testCase.referenceBaseURL)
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
	assertConnectorOptionsFixedShape(t, contracts.DomainAudio, first.Body.String())
}

// assertConnectorOptionsFixedShape 断言载荷每项固定字段集合：P2a 十字段 + 复
// 审补入的 vendorCode/protocolSurfaceCode 身份字段 + T254 补入的
// providerProtocolProfileId（过渡期档案身份）+ 2026-11-30 协议面改造补入的
// protocolFaces（registry 面声明投影）+ 2026-12-02 五域协议选择仅五域携带的
// domainProtocol，且无内部注册表字段（词表/操作模板/base 后缀/凭据 schema
// 键/URL builder/认证策略）。chat 域固定 14 键，五域固定 15 键。
func assertConnectorOptionsFixedShape(t *testing.T, domain, body string) {
	t.Helper()
	wantKeys := []string{
		"connectorId", "displayName", "domains", "vendorCode", "driverCode",
		"protocolFamily", "protocolFaces", "protocolProfileId", "defaultProtocolProfile",
		"protocolSurfaceCode", "credentialFields", "defaultBaseUrl",
		"defaultSupportedModels", "endpointModeCombos",
	}
	fiveDomain := domain != contracts.DomainChat
	if fiveDomain {
		wantKeys = append(wantKeys, "domainProtocol")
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
		if fiveDomain {
			protocol, ok := item["domainProtocol"].(map[string]any)
			if !ok || len(protocol) != 2 {
				t.Fatalf("item %d domainProtocol 必须是 {code,label} 两键对象（%v）", index, item["domainProtocol"])
			}
			code, _ := protocol["code"].(string)
			label, _ := protocol["label"].(string)
			if code == "" || label == "" {
				t.Fatalf("item %d domainProtocol code/label 为空（%v）", index, protocol)
			}
		} else if _, present := item["domainProtocol"]; present {
			t.Fatalf("item %d chat 域不得携带 domainProtocol", index)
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
//   - 普通用户（role=user）?domain=chat 得 200 + 13 项（管理面/个人面共用）；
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
	if len(envelope.Data) != 21 {
		t.Fatalf("普通用户 chat 连接器数 = %d, want 21", len(envelope.Data))
	}

	status, body = do(t, "/__aisys__/api/accounts/connector-options", true)
	if status != http.StatusBadRequest || !strings.Contains(body, "连接器域参数无效") {
		t.Fatalf("缺 domain = %d %s, want 400 连接器域参数无效（不得落入 {id} 404）", status, body)
	}
	if strings.Contains(body, "账户不存在") {
		t.Fatalf("connector-options 被 /accounts/{id} 路由吞掉：%s", body)
	}
}
