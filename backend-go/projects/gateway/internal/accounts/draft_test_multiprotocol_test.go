package accounts

// 多协议编辑态草稿测试与 codex_responses 清理完整矩阵：
//   - 解析层：可选 protocols / testProtocol 键校验与归一，向下兼容旧键；
//   - 已保存十家真实厂商（GPT / Gemini）草稿：同 preset 声明面内切换放行、
//     跨协议族 / 非声明面 / 冲突协议族 / 换 providerCode / 授权账户均 400 拒绝；
//   - 已保存 generic 账户草稿：跨协议族切 messages（/v1）与 generate_content
//     （/v1beta），含滞留 connectionPresetCode 清理与端到端 HTTP POST /{id}/test；
//   - 非对话五域（audio / image）已保存账户草稿：禁止换协议或传多协议字段；
//   - 未保存草稿（POST /test-draft & prepareAccountDraftTestSnapshot）：支持
//     protocols + testProtocol、校验成员关系、ClientCompatibility 恒为 openai_standard；
//   - POST /test-draft-options：切协议后模型选项与请求形态同步返回新协议形态。

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func sortedDraftModes(draft *TestDraftSnapshot) []string {
	modes := supportedEndpointModesFromCredentials(Credentials(draft.Credentials))
	slices.Sort(modes)
	return modes
}

func TestDraftTestMultiProtocolParse(t *testing.T) {
	base := func(overrides map[string]any) map[string]any {
		record := map[string]any{
			"providerCode": "gpt",
			"name":         "多协议解析",
			"type":         "api_key",
			"groupId":      "grp-1",
		}
		for k, v := range overrides {
			record[k] = v
		}
		return record
	}

	// 合法 protocols + testProtocol：去空白、转小写、忽略空元素。
	input, message := parseTestDraftAccountInput(base(map[string]any{
		"protocols":    []any{" Chat_Completions ", "  ", "RESPONSES"},
		"testProtocol": " Responses ",
	}))
	if message != "" || input == nil {
		t.Fatalf("合法多协议载荷应通过：%q", message)
	}
	assertProtocolFaceModes(t, input.Protocols, []string{"chat_completions", "responses"})
	if input.TestProtocol != "responses" {
		t.Fatalf("testProtocol 应归一小写：%q", input.TestProtocol)
	}

	// nil 或缺省时保持向后兼容（仅提交 protocolFace / protocolFamily）。
	input, message = parseTestDraftAccountInput(base(map[string]any{
		"protocols":      nil,
		"testProtocol":   nil,
		"protocolFace":   " Responses ",
		"protocolFamily": " OpenAI ",
	}))
	if message != "" || input == nil {
		t.Fatalf("nil 多协议键应向下兼容：%q", message)
	}
	if input.Protocols != nil || input.TestProtocol != "" || input.ProtocolFace != "responses" || input.ProtocolFamily != "openai" {
		t.Fatalf("向下兼容解析异常：%+v", input)
	}

	// 非法类型一律报 400「账户测试参数无效」。
	badCases := []struct {
		name      string
		overrides map[string]any
	}{
		{"protocols 非数组", map[string]any{"protocols": "chat_completions"}},
		{"protocols 含非字符串元素", map[string]any{"protocols": []any{"chat_completions", 123}}},
		{"testProtocol 非字符串", map[string]any{"testProtocol": []any{"responses"}}},
		{"testProtocol 为数字", map[string]any{"testProtocol": 42}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, msg := parseTestDraftAccountInput(base(tc.overrides)); msg != "账户测试参数无效" {
				t.Fatalf("%s：期望 400「账户测试参数无效」，got %q", tc.name, msg)
			}
		})
	}
}

func TestDraftTestMultiProtocolSavedVendor(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "gemini")
	groupID := "grp-default-" + adminID
	access := AccessScope{ViewerID: adminID, IsAdmin: true}

	// 创建 GPT 已保存 responses 账户。
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		protocolFaceCreateBody(t, "mp-gpt-responses", "gpt", "openai", "responses",
			"https://api.openai.com/v1", "", "gpt-4o-mini"))
	if code != http.StatusCreated {
		t.Fatalf("create gpt responses: %d %v", code, payload)
	}
	gptID := dataMap(t, payload)["id"].(string)
	view, err := env.store.FindAccountForTestView(context.Background(), access, gptID)
	if err != nil || view == nil {
		t.Fatalf("FindAccountForTestView: %v %v", view, err)
	}

	baseDraft := func() *TestDraftAccountInput {
		return &TestDraftAccountInput{
			ProviderCode:            "gpt",
			Name:                    "mp-gpt-responses",
			GroupID:                 groupID,
			BaseURL:                 "https://api.openai.com/v1",
			Credentials:             Credentials{"api_key": "sk-mp-gpt"},
			SupportedModels:         []string{"gpt-4o-mini"},
			HealthCheckModel:        "gpt-4o-mini",
			HealthCheckEndpointMode: "chat_sse",
		}
	}

	t.Run("GPT responses 账户传 protocolFace 切 chat_completions 成功且为 openai_standard", func(t *testing.T) {
		in := baseDraft()
		in.ProtocolFace = "chat_completions"
		draft, err := env.store.savedAccountDraftTestSnapshot(context.Background(), view, in, access)
		if err != nil {
			t.Fatalf("同 preset 切 chat_completions 应成功：%v", err)
		}
		assertProtocolFaceModes(t, sortedDraftModes(draft), []string{"chat_json", "chat_sse"})
		if draft.HealthCheckEndpointMode != "chat_sse" {
			t.Fatalf("healthCheckEndpointMode = %q, want chat_sse", draft.HealthCheckEndpointMode)
		}
		if draft.ClientCompatibility != "openai_standard" {
			t.Fatalf("clientCompatibility = %q, want openai_standard", draft.ClientCompatibility)
		}
	})

	t.Run("GPT responses 账户传 protocols + testProtocol 切 chat_completions 成功", func(t *testing.T) {
		in := baseDraft()
		in.Protocols = []string{"chat_completions", "responses"}
		in.TestProtocol = "chat_completions"
		in.ProtocolFace = "responses" // TestProtocol 优先于滞留旧 ProtocolFace
		draft, err := env.store.savedAccountDraftTestSnapshot(context.Background(), view, in, access)
		if err != nil {
			t.Fatalf("多协议切 chat_completions 应成功：%v", err)
		}
		assertProtocolFaceModes(t, sortedDraftModes(draft), []string{"chat_json", "chat_sse"})
		if draft.ClientCompatibility != "openai_standard" {
			t.Fatalf("clientCompatibility = %q, want openai_standard", draft.ClientCompatibility)
		}
	})

	t.Run("GPT responses 账户传 protocols 但 testProtocol 不在其中 → 400", func(t *testing.T) {
		in := baseDraft()
		in.Protocols = []string{"chat_completions"}
		in.TestProtocol = "responses"
		in.HealthCheckEndpointMode = "responses_sse"
		_, err := env.store.savedAccountDraftTestSnapshot(context.Background(), view, in, access)
		if validationErr, ok := err.(*ValidationError); !ok || validationErr.Message != "测试协议必须属于支持协议" {
			t.Fatalf("期望 400「测试协议必须属于支持协议」，got %v", err)
		}
	})

	t.Run("GPT responses 账户跨协议族切 messages → 400", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			in   func() *TestDraftAccountInput
		}{
			{
				name: "protocolFace=messages",
				in: func() *TestDraftAccountInput {
					d := baseDraft()
					d.ProtocolFace = "messages"
					d.HealthCheckEndpointMode = "messages_sse"
					return d
				},
			},
			{
				name: "protocols 含跨族 messages",
				in: func() *TestDraftAccountInput {
					d := baseDraft()
					d.Protocols = []string{"chat_completions", "messages"}
					d.TestProtocol = "chat_completions"
					return d
				},
			},
			{
				name: "显式 protocolFamily 与目标面冲突",
				in: func() *TestDraftAccountInput {
					d := baseDraft()
					d.ProtocolFace = "chat_completions"
					d.ProtocolFamily = "anthropic"
					return d
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := env.store.savedAccountDraftTestSnapshot(context.Background(), view, tc.in(), access)
				if validationErr, ok := err.(*ValidationError); !ok || validationErr.Message != "账户测试草稿与当前账户协议不一致" {
					t.Fatalf("%s：期望 400「账户测试草稿与当前账户协议不一致」，got %v", tc.name, err)
				}
			})
		}
	})

	t.Run("Gemini OpenAI Chat 账户试图切未声明面 responses → 400", func(t *testing.T) {
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
			protocolFaceCreateBody(t, "mp-gemini-openai", "gemini", "openai", "chat_completions",
				"https://generativelanguage.googleapis.com/v1beta/openai", "", "gemini-2.5-flash"))
		if code != http.StatusCreated {
			t.Fatalf("create gemini openai: %d %v", code, payload)
		}
		geminiID := dataMap(t, payload)["id"].(string)
		geminiView, err := env.store.FindAccountForTestView(context.Background(), access, geminiID)
		if err != nil || geminiView == nil {
			t.Fatalf("FindAccountForTestView gemini: %v %v", geminiView, err)
		}
		_, err = env.store.savedAccountDraftTestSnapshot(context.Background(), geminiView, &TestDraftAccountInput{
			ProviderCode:            "gemini",
			ProtocolFace:            "responses",
			Name:                    "mp-gemini-openai",
			GroupID:                 groupID,
			BaseURL:                 "https://generativelanguage.googleapis.com/v1beta/openai",
			Credentials:             Credentials{"api_key": "sk-mp-gem"},
			SupportedModels:         []string{"gemini-2.5-flash"},
			HealthCheckModel:        "gemini-2.5-flash",
			HealthCheckEndpointMode: "responses_sse",
		}, access)
		if validationErr, ok := err.(*ValidationError); !ok || validationErr.Message != "账户测试草稿与当前账户协议不一致" {
			t.Fatalf("Gemini OpenAI 切未声明面 responses 应 400「账户测试草稿与当前账户协议不一致」，got %v", err)
		}
	})

	t.Run("硬门禁：更换 providerCode 仍 400", func(t *testing.T) {
		in := baseDraft()
		in.ProviderCode = "gemini"
		_, err := env.store.savedAccountDraftTestSnapshot(context.Background(), view, in, access)
		if validationErr, ok := err.(*ValidationError); !ok || validationErr.Message != "账户测试草稿与当前账户不一致" {
			t.Fatalf("换 providerCode 应 400「账户测试草稿与当前账户不一致」，got %v", err)
		}
	})

	t.Run("硬门禁：授权账户草稿仍 400", func(t *testing.T) {
		authView := *view
		authView.item.AccessType = "authorized"
		_, err := env.store.savedAccountDraftTestSnapshot(context.Background(), &authView, baseDraft(), access)
		if validationErr, ok := err.(*ValidationError); !ok || validationErr.Message != "授权账户测试不支持使用未保存表单配置" {
			t.Fatalf("授权账户草稿应 400「授权账户测试不支持使用未保存表单配置」，got %v", err)
		}
	})
}

func TestDraftTestMultiProtocolSavedGenericCrossFamily(t *testing.T) {
	env := newTestFamilyEnv(t, &fakeTestEffects{accept: true})
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "generic")
	groupID := "grp-default-" + adminID
	access := AccessScope{ViewerID: adminID, IsAdmin: true}

	// 创建 generic 已保存 responses 账户（站点根 https://relay.example）。
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		genericCreateBody(t, "mp-generic-responses", []string{"gpt-4o-mini"}, []string{"responses"}, "responses"))
	if code != http.StatusCreated {
		t.Fatalf("create generic responses: %d %v", code, payload)
	}
	accountID := dataMap(t, payload)["id"].(string)
	view, err := env.store.FindAccountForTestView(context.Background(), access, accountID)
	if err != nil || view == nil {
		t.Fatalf("FindAccountForTestView generic: %v %v", view, err)
	}

	t.Run("generic responses 跨族切 Anthropic messages：派生 /v1、messages 形态、清旧 preset", func(t *testing.T) {
		draft, err := env.store.savedAccountDraftTestSnapshot(context.Background(), view, &TestDraftAccountInput{
			ProviderCode:            "generic",
			ConnectionPresetCode:    "generic_openai_v1", // 滞留旧 preset，不得干扰跨族解析
			Protocols:               []string{"responses", "messages"},
			TestProtocol:            "messages",
			BaseURL:                 "https://relay.example",
			Name:                    "mp-generic-responses",
			GroupID:                 groupID,
			Credentials:             Credentials{"api_key": "sk-generic-mp"},
			SupportedModels:         []string{"gpt-4o-mini"},
			HealthCheckModel:        "gpt-4o-mini",
			HealthCheckEndpointMode: "messages_sse",
		}, access)
		if err != nil {
			t.Fatalf("generic 跨族切 messages 应成功：%v", err)
		}
		if got := draft.Credentials["base_url"]; got != "https://relay.example/v1" {
			t.Fatalf("messages base_url = %v, want https://relay.example/v1", got)
		}
		if draft.ConnectionPresetCode == nil || *draft.ConnectionPresetCode != "generic_anthropic_v1" {
			t.Fatalf("connectionPresetCode = %v, want generic_anthropic_v1", draft.ConnectionPresetCode)
		}
		if draft.ProtocolCode == nil || *draft.ProtocolCode != "anthropic" || draft.ProtocolVersion == nil || *draft.ProtocolVersion != "v1" {
			t.Fatalf("protocol = %v/%v, want anthropic/v1", draft.ProtocolCode, draft.ProtocolVersion)
		}
		assertProtocolFaceModes(t, sortedDraftModes(draft), []string{"message_token_counting", "messages_json", "messages_sse"})
		if draft.HealthCheckEndpointMode != "messages_sse" {
			t.Fatalf("healthCheckEndpointMode = %q, want messages_sse", draft.HealthCheckEndpointMode)
		}
		if draft.ClientCompatibility != "openai_standard" {
			t.Fatalf("clientCompatibility = %q, want openai_standard", draft.ClientCompatibility)
		}
	})

	t.Run("generic responses 跨族切 Gemini generate_content：剥 /v1 派生 /v1beta", func(t *testing.T) {
		draft, err := env.store.savedAccountDraftTestSnapshot(context.Background(), view, &TestDraftAccountInput{
			ProviderCode:            "generic",
			ConnectionPresetCode:    "generic_openai_v1",
			Protocols:               []string{"chat_completions", "generate_content"},
			TestProtocol:            "generate_content",
			BaseURL:                 "https://relay.example/v1",
			Name:                    "mp-generic-responses",
			GroupID:                 groupID,
			Credentials:             Credentials{"api_key": "sk-generic-mp"},
			SupportedModels:         []string{"gpt-4o-mini"},
			HealthCheckModel:        "gpt-4o-mini",
			HealthCheckEndpointMode: "generate_content_json",
		}, access)
		if err != nil {
			t.Fatalf("generic 跨族切 generate_content 应成功：%v", err)
		}
		if got := draft.Credentials["base_url"]; got != "https://relay.example/v1beta" {
			t.Fatalf("generate_content base_url = %v, want https://relay.example/v1beta", got)
		}
		if draft.ConnectionPresetCode == nil || *draft.ConnectionPresetCode != "generic_gemini_v1beta" {
			t.Fatalf("connectionPresetCode = %v, want generic_gemini_v1beta", draft.ConnectionPresetCode)
		}
		if draft.ProtocolCode == nil || *draft.ProtocolCode != "gemini" || draft.ProtocolVersion == nil || *draft.ProtocolVersion != "v1beta" {
			t.Fatalf("protocol = %v/%v, want gemini/v1beta", draft.ProtocolCode, draft.ProtocolVersion)
		}
		assertProtocolFaceModes(t, sortedDraftModes(draft), []string{
			"count_tokens", "embed_content", "generate_content_json", "generate_content_sse",
			"interactions_json", "interactions_sse",
		})
		if draft.HealthCheckEndpointMode != "generate_content_json" {
			t.Fatalf("healthCheckEndpointMode = %q, want generate_content_json", draft.HealthCheckEndpointMode)
		}
		if draft.ClientCompatibility != "openai_standard" {
			t.Fatalf("clientCompatibility = %q, want openai_standard", draft.ClientCompatibility)
		}
	})

	t.Run("HTTP POST /accounts/{id}/test 跨族草稿端到端入队", func(t *testing.T) {
		body, err := json.Marshal(map[string]any{
			"model":            "gpt-4o-mini",
			"testEndpointMode": "generate_content_json",
			"account": map[string]any{
				"providerCode":            "generic",
				"connectionPresetCode":    "generic_openai_v1",
				"protocols":               []string{"chat_completions", "generate_content"},
				"testProtocol":            "generate_content",
				"baseUrl":                 "https://relay.example",
				"name":                    "mp-generic-responses",
				"type":                    "api_key",
				"groupId":                 groupID,
				"credentials":             map[string]any{"api_key": "sk-generic-mp"},
				"supportedModels":         testSupportModelObjects("gpt-4o-mini"),
				"healthCheckModel":        "gpt-4o-mini",
				"healthCheckEndpointMode": "generate_content_json",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		code, resp := env.do(t, http.MethodPost, "/__aisys__/api/accounts/"+accountID+"/test", string(body))
		if code != http.StatusAccepted {
			t.Fatalf("POST /{id}/test 跨族草稿期望 202，got %d %v", code, resp)
		}
		task := dataMap(t, resp)
		if task["protocolCode"] != "gemini" || task["protocolVersion"] != "v1beta" {
			t.Fatalf("任务协议应同步为草稿新协议 gemini/v1beta，got %v/%v", task["protocolCode"], task["protocolVersion"])
		}
		if task["testEndpointMode"] != "generate_content_json" {
			t.Fatalf("testEndpointMode = %v, want generate_content_json", task["testEndpointMode"])
		}
	})
}

func TestDraftTestMultiProtocolSavedNonChatRejected(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	groupID := "grp-default-" + adminID
	access := AccessScope{ViewerID: adminID, IsAdmin: true}

	for _, tc := range []struct {
		domain string
		model  string
		mode   string
	}{
		{"audio", "gpt-4o-audio", "audio_speech"},
		{"image", "gpt-image-1", "images_json"},
	} {
		t.Run(tc.domain+" 域禁止换协议或传多协议字段", func(t *testing.T) {
			code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
				protocolFaceCreateBody(t, "mp-nonchat-"+tc.domain, "gpt", "openai", tc.domain,
					"https://api.openai.com/v1", tc.domain, tc.model))
			if code != http.StatusCreated {
				t.Fatalf("create %s: %d %v", tc.domain, code, payload)
			}
			accountID := dataMap(t, payload)["id"].(string)
			view, err := env.store.FindAccountForTestView(context.Background(), access, accountID)
			if err != nil || view == nil {
				t.Fatalf("FindAccountForTestView %s: %v %v", tc.domain, view, err)
			}

			makeBase := func() *TestDraftAccountInput {
				return &TestDraftAccountInput{
					ProviderCode:    "gpt",
					Name:            "mp-nonchat-" + tc.domain,
					GroupID:         groupID,
					BaseURL:         "https://api.openai.com/v1",
					Credentials:     Credentials{"api_key": "sk-nonchat-" + tc.domain},
					SupportedModels: []string{tc.model},
				}
			}

			// 正常同域草稿放行。
			draft, err := env.store.savedAccountDraftTestSnapshot(context.Background(), view, makeBase(), access)
			if err != nil {
				t.Fatalf("%s 同域草稿应放行：%v", tc.domain, err)
			}
			if draft.CapabilityDomain != tc.domain || draft.HealthCheckEndpointMode != tc.mode {
				t.Fatalf("%s 快照域/形态异常：%q %q", tc.domain, draft.CapabilityDomain, draft.HealthCheckEndpointMode)
			}

			// 尝试换面 / 换族 / 传 protocols / 传 testProtocol → 均 400「账户测试草稿与当前账户协议不一致」。
			rejected := []struct {
				name   string
				mutate func(*TestDraftAccountInput)
			}{
				{"改 protocolFace", func(in *TestDraftAccountInput) { in.ProtocolFace = "chat_completions" }},
				{"改 protocolFamily", func(in *TestDraftAccountInput) { in.ProtocolFamily = "anthropic" }},
				{"传 protocols", func(in *TestDraftAccountInput) { in.Protocols = []string{"chat_completions"} }},
				{"传 testProtocol", func(in *TestDraftAccountInput) { in.TestProtocol = "chat_completions" }},
			}
			for _, bad := range rejected {
				in := makeBase()
				bad.mutate(in)
				_, err := env.store.savedAccountDraftTestSnapshot(context.Background(), view, in, access)
				if validationErr, ok := err.(*ValidationError); !ok || validationErr.Message != "账户测试草稿与当前账户协议不一致" {
					t.Fatalf("%s/%s：期望 400「账户测试草稿与当前账户协议不一致」，got %v", tc.domain, bad.name, err)
				}
			}
		})
	}
}

func TestDraftTestMultiProtocolUnsavedDraft(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "generic")
	groupID := "grp-default-" + adminID
	access := AccessScope{ViewerID: adminID, IsAdmin: true}

	t.Run("GPT responses 未保存草稿 clientCompatibility 固定为 openai_standard", func(t *testing.T) {
		draft, err := env.store.prepareAccountDraftTestSnapshot(context.Background(), &TestDraftAccountInput{
			ProviderCode:            "gpt",
			Protocols:               []string{"chat_completions", "responses"},
			TestProtocol:            "responses",
			Name:                    "unsaved-gpt-resp",
			GroupID:                 groupID,
			BaseURL:                 "https://api.openai.com/v1",
			Credentials:             Credentials{"api_key": "sk-unsaved-gpt"},
			SupportedModels:         []string{"gpt-4o-mini"},
			HealthCheckModel:        "gpt-4o-mini",
			HealthCheckEndpointMode: "responses_sse",
		}, access, "")
		if err != nil {
			t.Fatalf("未保存 GPT responses 草稿应成功：%v", err)
		}
		assertProtocolFaceModes(t, sortedDraftModes(draft), []string{"responses_json", "responses_sse"})
		if draft.ClientCompatibility != "openai_standard" {
			t.Fatalf("clientCompatibility = %q, want openai_standard", draft.ClientCompatibility)
		}
	})

	t.Run("未保存草稿省略 testProtocol 时取 protocols[0]", func(t *testing.T) {
		draft, err := env.store.prepareAccountDraftTestSnapshot(context.Background(), &TestDraftAccountInput{
			ProviderCode:            "gpt",
			Protocols:               []string{"responses", "chat_completions"},
			Name:                    "unsaved-gpt-first",
			GroupID:                 groupID,
			BaseURL:                 "https://api.openai.com/v1",
			Credentials:             Credentials{"api_key": "sk-unsaved-gpt"},
			SupportedModels:         []string{"gpt-4o-mini"},
			HealthCheckModel:        "gpt-4o-mini",
			HealthCheckEndpointMode: "responses_sse",
		}, access, "")
		if err != nil {
			t.Fatalf("应按 protocols[0]=responses 解析：%v", err)
		}
		assertProtocolFaceModes(t, sortedDraftModes(draft), []string{"responses_json", "responses_sse"})
		if draft.ClientCompatibility != "openai_standard" {
			t.Fatalf("clientCompatibility = %q, want openai_standard", draft.ClientCompatibility)
		}
	})

	t.Run("未保存草稿 testProtocol 不在 protocols 中 → 400", func(t *testing.T) {
		_, err := env.store.prepareAccountDraftTestSnapshot(context.Background(), &TestDraftAccountInput{
			ProviderCode:            "gpt",
			Protocols:               []string{"chat_completions"},
			TestProtocol:            "responses",
			Name:                    "unsaved-mismatch",
			GroupID:                 groupID,
			BaseURL:                 "https://api.openai.com/v1",
			Credentials:             Credentials{"api_key": "sk-unsaved-gpt"},
			SupportedModels:         []string{"gpt-4o-mini"},
			HealthCheckModel:        "gpt-4o-mini",
			HealthCheckEndpointMode: "responses_sse",
		}, access, "")
		if validationErr, ok := err.(*ValidationError); !ok || validationErr.Message != "测试协议必须属于支持协议" {
			t.Fatalf("期望 400「测试协议必须属于支持协议」，got %v", err)
		}
	})

	t.Run("未保存草稿空 protocols → 400", func(t *testing.T) {
		_, err := env.store.prepareAccountDraftTestSnapshot(context.Background(), &TestDraftAccountInput{
			ProviderCode:            "gpt",
			Protocols:               []string{},
			Name:                    "unsaved-empty-protocols",
			GroupID:                 groupID,
			BaseURL:                 "https://api.openai.com/v1",
			Credentials:             Credentials{"api_key": "sk-unsaved-gpt"},
			SupportedModels:         []string{"gpt-4o-mini"},
			HealthCheckModel:        "gpt-4o-mini",
			HealthCheckEndpointMode: "chat_sse",
		}, access, "")
		if validationErr, ok := err.(*ValidationError); !ok || validationErr.Message != "请选择至少一个支持协议" {
			t.Fatalf("期望 400「请选择至少一个支持协议」，got %v", err)
		}
	})

	t.Run("未保存草稿非 generic 厂商跨协议族多协议 → 400", func(t *testing.T) {
		_, err := env.store.prepareAccountDraftTestSnapshot(context.Background(), &TestDraftAccountInput{
			ProviderCode:            "gpt",
			Protocols:               []string{"chat_completions", "messages"},
			TestProtocol:            "chat_completions",
			Name:                    "unsaved-gpt-cross-family",
			GroupID:                 groupID,
			BaseURL:                 "https://api.openai.com/v1",
			Credentials:             Credentials{"api_key": "sk-unsaved-gpt"},
			SupportedModels:         []string{"gpt-4o-mini"},
			HealthCheckModel:        "gpt-4o-mini",
			HealthCheckEndpointMode: "chat_sse",
		}, access, "")
		if validationErr, ok := err.(*ValidationError); !ok || validationErr.Message != "当前供应商不支持跨协议族多协议" {
			t.Fatalf("期望 400「当前供应商不支持跨协议族多协议」，got %v", err)
		}
	})

	t.Run("未保存草稿 generic 多协议跨族派生 /v1beta", func(t *testing.T) {
		draft, err := env.store.prepareAccountDraftTestSnapshot(context.Background(), &TestDraftAccountInput{
			ProviderCode:            "generic",
			Protocols:               []string{"chat_completions", "generate_content"},
			TestProtocol:            "generate_content",
			BaseURL:                 "https://relay.example",
			Name:                    "unsaved-generic-gem",
			GroupID:                 groupID,
			Credentials:             Credentials{"api_key": "sk-unsaved-gen"},
			SupportedModels:         []string{"gemini-2.5-flash"},
			HealthCheckModel:        "gemini-2.5-flash",
			HealthCheckEndpointMode: "generate_content_json",
		}, access, "")
		if err != nil {
			t.Fatalf("generic 未保存多协议草稿应成功：%v", err)
		}
		if got := draft.Credentials["base_url"]; got != "https://relay.example/v1beta" {
			t.Fatalf("base_url = %v, want https://relay.example/v1beta", got)
		}
		if draft.ClientCompatibility != "openai_standard" {
			t.Fatalf("clientCompatibility = %q, want openai_standard", draft.ClientCompatibility)
		}
	})
}

func TestDraftTestMultiProtocolTestDraftOptions(t *testing.T) {
	env, adminID, _ := w2DispatchEnv(t, true)
	env.seedVendor(t, "generic")
	groupID := "grp-default-" + adminID
	seedDraftCatalogExtra(t, env)
	base := "/__aisys__/api/accounts"

	extractModes := func(t *testing.T, payload map[string]any, modelID string) []string {
		t.Helper()
		for _, raw := range dataArray(t, payload) {
			item := raw.(map[string]any)
			if item["id"] == modelID {
				out := []string{}
				for _, m := range item["testEndpointModes"].([]any) {
					out = append(out, m.(string))
				}
				return out
			}
		}
		t.Fatalf("options 缺少模型 %s：%v", modelID, payload)
		return nil
	}

	t.Run("GPT 草稿切协议后 test-draft-options 返回对应新协议形态", func(t *testing.T) {
		for _, tc := range []struct {
			testProtocol string
			healthMode   string
			wantModes    []string
		}{
			{"responses", "responses_sse", []string{"responses_json", "responses_sse"}},
			{"chat_completions", "chat_sse", []string{"chat_json", "chat_sse"}},
		} {
			body, err := json.Marshal(map[string]any{
				"account": map[string]any{
					"providerCode":            "gpt",
					"protocols":               []string{"chat_completions", "responses"},
					"testProtocol":            tc.testProtocol,
					"baseUrl":                 "https://api.openai.com/v1",
					"name":                    "gpt-opt-switch",
					"type":                    "api_key",
					"groupId":                 groupID,
					"credentials":             map[string]any{"api_key": "sk-opt-gpt"},
					"supportedModels":         testSupportModelObjects("gpt-4o-mini"),
					"healthCheckModel":        "gpt-4o-mini",
					"healthCheckEndpointMode": tc.healthMode,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			code, payload := env.do(t, http.MethodPost, base+"/test-draft-options", string(body))
			if code != http.StatusOK {
				t.Fatalf("testProtocol=%s test-draft-options: %d %v", tc.testProtocol, code, payload)
			}
			got := extractModes(t, payload, "gpt-4.1")
			slices.Sort(got)
			assertProtocolFaceModes(t, got, tc.wantModes)
		}
	})

	t.Run("generic 草稿跨族切 messages / generate_content 后 test-draft-options 返回新协议形态", func(t *testing.T) {
		for _, tc := range []struct {
			testProtocol string
			healthMode   string
			wantModes    []string
		}{
			{"messages", "messages_sse", []string{"messages_json", "messages_sse"}},
			{"generate_content", "generate_content_json", []string{
				"generate_content_json", "generate_content_sse", "interactions_json", "interactions_sse",
			}},
		} {
			body, err := json.Marshal(map[string]any{
				"account": map[string]any{
					"providerCode":            "generic",
					"connectionPresetCode":    "generic_openai_v1", // 旧滞留 preset 不应干扰
					"protocols":               []string{"chat_completions", tc.testProtocol},
					"testProtocol":            tc.testProtocol,
					"baseUrl":                 "https://relay.example",
					"name":                    "generic-opt-switch",
					"type":                    "api_key",
					"groupId":                 groupID,
					"credentials":             map[string]any{"api_key": "sk-opt-gen"},
					"supportedModels":         testSupportModelObjects("custom-relay-model"),
					"healthCheckModel":        "custom-relay-model",
					"healthCheckEndpointMode": tc.healthMode,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			code, payload := env.do(t, http.MethodPost, base+"/test-draft-options", string(body))
			if code != http.StatusOK {
				t.Fatalf("generic %s test-draft-options: %d %v", tc.testProtocol, code, payload)
			}
			got := extractModes(t, payload, "custom-relay-model")
			slices.Sort(got)
			assertProtocolFaceModes(t, got, tc.wantModes)
		}
	})

	t.Run("test-draft-options testProtocol 不在 protocols 中 → 400", func(t *testing.T) {
		body, err := json.Marshal(map[string]any{
			"account": map[string]any{
				"providerCode":            "gpt",
				"protocols":               []string{"chat_completions"},
				"testProtocol":            "responses",
				"baseUrl":                 "https://api.openai.com/v1",
				"name":                    "gpt-opt-bad",
				"type":                    "api_key",
				"groupId":                 groupID,
				"credentials":             map[string]any{"api_key": "sk-opt-gpt"},
				"supportedModels":         testSupportModelObjects("gpt-4o-mini"),
				"healthCheckModel":        "gpt-4o-mini",
				"healthCheckEndpointMode": "responses_sse",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		code, payload := env.do(t, http.MethodPost, base+"/test-draft-options", string(body))
		if code != http.StatusBadRequest || !strings.Contains(payload["message"].(string), "测试协议必须属于支持协议") {
			t.Fatalf("期望 400「测试协议必须属于支持协议」，got %d %v", code, payload)
		}
	})
}
