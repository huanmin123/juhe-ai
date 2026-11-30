package accounts

import (
	"net/http"
	"testing"
)

// 管理页真实载荷只提交顶层 baseUrl（credentials 仅 api_key）。创建链必须把
// 连接解析出的地址回写凭据，否则 normalized 凭据因缺 base_url 直接 400；
// PATCH 同时改 baseUrl 与 apiKey 时两处事实必须保持同一地址，编辑详情与
// 克隆上下文也必须回显连接行地址。
func TestManagementPayloadBaseURLSingleSource(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	const firstBaseURL = "https://proxy-one.example.com/v1"
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		`{"providerCode":"gpt","name":"front-payload","protocolFamily":"openai","baseUrl":"`+firstBaseURL+`",`+
			`"credentials":{"api_key":"sk-front-1"},"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],`+
			`"healthCheckModel":"gpt-4o-mini","status":"active"}`)
	if code != http.StatusCreated {
		t.Fatalf("前端真实载荷创建应成功：%d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)
	if got := env.queryCell(t, `SELECT base_url FROM account_connections WHERE account_id = ?`, id); got != firstBaseURL {
		t.Fatalf("连接行 base_url=%q", got)
	}
	if got := credentialBaseURL(t, env, id); got != firstBaseURL {
		t.Fatalf("凭据 base_url 未与连接同源：%q", got)
	}

	// 同一请求改地址 + 改 Key：凭据不得用旧地址覆盖连接行。
	const secondBaseURL = "https://proxy-two.example.com/v1"
	code, payload = env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"baseUrl":"`+secondBaseURL+`","credentials":{"api_key":"sk-front-2"}}`)
	if code != http.StatusOK {
		t.Fatalf("同请求改 baseUrl + apiKey 应成功：%d %v", code, payload)
	}
	if got := env.queryCell(t, `SELECT base_url FROM account_connections WHERE account_id = ?`, id); got != secondBaseURL {
		t.Fatalf("连接行被旧凭据地址覆盖：%q", got)
	}
	if got := credentialBaseURL(t, env, id); got != secondBaseURL {
		t.Fatalf("PATCH 后凭据 base_url=%q", got)
	}
	if got := env.queryCell(t, `SELECT credential_mask FROM accounts WHERE id = ?`, id); got == "" {
		t.Fatal("PATCH 后凭据掩码为空")
	}

	// 编辑详情回显连接行地址（顶层 + 凭据内一致）。
	code, detail := env.do(t, http.MethodGet, "/__aisys__/api/accounts/"+id, "")
	if code != http.StatusOK {
		t.Fatalf("详情读取失败：%d %v", code, detail)
	}
	detailData := dataMap(t, detail)
	if detailData["baseUrl"] != secondBaseURL {
		t.Fatalf("详情顶层 baseUrl=%v", detailData["baseUrl"])
	}
	detailCredentials := detailData["credentials"].(map[string]any)
	if detailCredentials["base_url"] != secondBaseURL {
		t.Fatalf("详情凭据 base_url=%v", detailCredentials["base_url"])
	}

	// 克隆上下文回显同一地址，克隆副本不会拨旧域名。
	code, clone := env.do(t, http.MethodGet, "/__aisys__/api/accounts/"+id+"/clone-context", "")
	if code != http.StatusOK {
		t.Fatalf("克隆上下文读取失败：%d %v", code, clone)
	}
	if got := dataMap(t, clone)["baseUrl"]; got != secondBaseURL {
		t.Fatalf("克隆上下文 baseUrl=%v", got)
	}
}

func credentialBaseURL(t *testing.T, env *testEnv, accountID string) string {
	t.Helper()
	sealed := env.queryCell(t, `SELECT credentials_encrypted FROM accounts WHERE id = ?`, accountID)
	credentials := Credentials{}
	if err := DecryptJSON(testSecret, sealed, &credentials); err != nil {
		t.Fatalf("解密凭据：%v", err)
	}
	return credentialValueJSONString(credentials["base_url"])
}

func credentialValueJSONString(value any) string {
	text, _ := value.(string)
	return text
}

// 省略 protocolFamily 时默认族必须取 vendor 默认连接 preset（OpenAI），
// 不能按 registry 字典序落到 Anthropic 档（DeepSeek/GLM/Kimi 的 Anthropic
// preset 排在 OpenAI 之前）。
func TestCreateOmittingProtocolFamilyUsesVendorDefault(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	for _, tc := range []struct {
		vendor string
		preset string
	}{
		{"deepseek", "deepseek_openai_v1"},
		{"glm", "glm_general_openai_v1"},
		{"moonshot", "moonshot_openai_v1"},
	} {
		t.Run(tc.vendor, func(t *testing.T) {
			env.seedVendor(t, tc.vendor)
			code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
				`{"providerCode":"`+tc.vendor+`","name":"default-`+tc.vendor+`",`+
					`"credentials":{"api_key":"sk-default"},"supportedModels":[{"model":"m-default","matchMode":"exact"}],`+
					`"healthCheckModel":"m-default","status":"active"}`)
			if code != http.StatusCreated {
				t.Fatalf("%s 省略协议族创建应成功：%d %v", tc.vendor, code, payload)
			}
			id := dataMap(t, payload)["id"].(string)
			if got := env.queryCell(t, `SELECT connection_preset_code FROM account_connections WHERE account_id = ?`, id); got != tc.preset {
				t.Fatalf("%s 默认 preset=%q，want %q", tc.vendor, got, tc.preset)
			}
		})
	}
}
