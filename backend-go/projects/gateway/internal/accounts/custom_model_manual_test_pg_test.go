package accounts

// 目录外自定义模型人工测试回归（T282）：目录是字典不是门禁
// （自定义模型与模型映射设计 §3/§5.4）。账户/草稿声明的 exact 支持项即使不在
// 供应商目录，也必须进入 test-options 候选、通过单模型能力校验并真实投递到
// worker（worker 侧无目录门禁，model 经 ProbeModelOverride 直达上游）；prefix
// 项是末尾单星匹配模式而非具体模型，不进入候选与提交校验。

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountstest"
	capabilitydomain "github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
)

const customManualTestModel = "deepseek-v4.1-flash-fastest"

// seedCustomSupportItems 给账户补目录外 exact 支持项与 prefix 模式：
// 目录（models 单表）里没有 deepseek-v4.1-flash-fastest，也没有 deepseek-v4-*。
func seedCustomSupportItems(t *testing.T, env *testEnv, accountID string) {
	t.Helper()
	env.seedSupportItem(t, accountID, customManualTestModel)
	env.exec(t, `INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES (?, 'supmdl-prefix-custom', 'deepseek-v4-*', 'prefix', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
		ON CONFLICT (account_id, upstream_model) DO NOTHING`, accountID)
}

// testOptionModesByID 把 test-options / test-draft-options 的 data 数组投影成
// id → testEndpointModes，便于断言候选集合与形态。
func testOptionModesByID(t *testing.T, payload map[string]any) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, item := range dataArray(t, payload) {
		option, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("选项行不是对象：%v", item)
		}
		modes := []string{}
		for _, mode := range option["testEndpointModes"].([]any) {
			modes = append(modes, mode.(string))
		}
		out[option["id"].(string)] = modes
	}
	return out
}

// customModelDraftBody 在 w2DraftAccountBody 基础上把目录外 exact 支持项与
// prefix 模式放进草稿支持列表；检查模型保持 gpt-4o-mini（gpt 目录内）。
func customModelDraftBody(groupID string) string {
	return `"account":{"providerCode":"gpt",` +
		`"name":"目录外模型草稿","type":"api_key","groupId":"` + groupID + `",` +
		`"credentials":{"api_key":"sk-draft-123456","base_url":"https://api.openai.com/v1"},` +
		`"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"},` +
		`{"model":"` + customManualTestModel + `","matchMode":"exact"},` +
		`{"model":"deepseek-v4-*","matchMode":"prefix"}],` +
		`"healthCheckModel":"gpt-4o-mini","healthCheckEndpointMode":"chat_json"}`
}

func TestCustomModelManualTestSavedAccount(t *testing.T) {
	env, _, accountID := w2DispatchEnv(t, true)
	seedCustomSupportItems(t, env, accountID)
	// 目录追加一行，给 limit 截断臂制造「目录行优先于目录外支持项」的排序。
	seedDraftCatalogExtra(t, env)
	base := "/__aisys__/api/accounts/" + accountID

	t.Run("test-options 并入目录外 exact 支持项且 prefix 不入选", func(t *testing.T) {
		code, payload := env.do(t, http.MethodGet, base+"/test-options", "")
		if code != http.StatusOK {
			t.Fatalf("test-options 状态码：%d %v", code, payload)
		}
		modesByID := testOptionModesByID(t, payload)
		modes, ok := modesByID[customManualTestModel]
		if !ok {
			t.Fatalf("目录外 exact 支持项应进入候选：%v", modesByID)
		}
		// 目录外模型能力未知：形态按账户声明集与检查形态派生（chat_json 置顶）。
		want := []string{"chat_json", "chat_sse", "responses_sse", "responses_json"}
		if strings.Join(modes, ",") != strings.Join(want, ",") {
			t.Fatalf("目录外模型形态不一致：%v", modes)
		}
		if _, ok := modesByID["deepseek-v4-*"]; ok {
			t.Fatalf("prefix 模式不应进入候选：%v", modesByID)
		}
	})

	t.Run("limit 不截断账户已声明项", func(t *testing.T) {
		code, payload := env.do(t, http.MethodGet, base+"/test-options?limit=1", "")
		if code != http.StatusOK {
			t.Fatalf("limit=1 状态码：%d %v", code, payload)
		}
		modesByID := testOptionModesByID(t, payload)
		if _, ok := modesByID[customManualTestModel]; !ok {
			t.Fatalf("账户已声明的目录外模型被 limit 截断：%v", modesByID)
		}
	})

	t.Run("单模型能力接口放行目录外 exact 支持项", func(t *testing.T) {
		code, payload := env.do(t, http.MethodGet, base+"/test-options/models/"+customManualTestModel, "")
		if code != http.StatusOK {
			t.Fatalf("目录外模型能力状态码：%d %v", code, payload)
		}
		data := dataMap(t, payload)
		if data["id"] != customManualTestModel {
			t.Fatalf("能力模型不一致：%v", data)
		}
		if modes := data["testEndpointModes"].([]any); len(modes) != 4 {
			t.Fatalf("能力形态数量不一致：%v", modes)
		}
	})

	t.Run("未声明模型与 prefix 模式仍拒绝", func(t *testing.T) {
		for _, model := range []string{"no-such-model", "deepseek-v4-*"} {
			code, payload := env.do(t, http.MethodGet, base+"/test-options/models/"+model, "")
			if code != http.StatusBadRequest || !strings.Contains(payload["message"].(string), "模型不在当前账户供应商可用目录中") {
				t.Fatalf("%s：期望 400 目录文案，实际 %d %v", model, code, payload)
			}
		}
	})

	t.Run("keyword 同时作用于目录外支持项", func(t *testing.T) {
		// pinned 只绕过 limit，不绕过 keyword：搜索 deepseek 时目录外名命中，
		// 目录行的 gpt-4.1 不命中；反向搜索时目录外名也不得残留。
		code, payload := env.do(t, http.MethodGet, base+"/test-options?keyword=deepseek", "")
		if code != http.StatusOK {
			t.Fatalf("keyword 命中状态码：%d %v", code, payload)
		}
		modesByID := testOptionModesByID(t, payload)
		if _, ok := modesByID[customManualTestModel]; !ok {
			t.Fatalf("keyword 命中时目录外支持项应返回：%v", modesByID)
		}
		if _, ok := modesByID["gpt-4.1"]; ok {
			t.Fatalf("keyword 不匹配的目录行不应返回：%v", modesByID)
		}
		code, payload = env.do(t, http.MethodGet, base+"/test-options?keyword=nomatch", "")
		if code != http.StatusOK {
			t.Fatalf("keyword 不命中状态码：%d %v", code, payload)
		}
		if _, ok := testOptionModesByID(t, payload)[customManualTestModel]; ok {
			t.Fatalf("keyword 不命中时目录外支持项不应残留：%v", payload)
		}
	})

	t.Run("selectedIds 不合成未声明模型", func(t *testing.T) {
		// selectedIds 只影响已存在候选的可见性，不得把任意客户端名字变成候选。
		code, payload := env.do(t, http.MethodGet, base+"/test-options?selectedIds=unlisted-model", "")
		if code != http.StatusOK {
			t.Fatalf("selectedIds 状态码：%d %v", code, payload)
		}
		if _, ok := testOptionModesByID(t, payload)["unlisted-model"]; ok {
			t.Fatalf("未声明模型不应因 selectedIds 进入候选：%v", payload)
		}
	})

	t.Run("目录内不可测行不因账户声明被放行", func(t *testing.T) {
		// 目录行已存在（audio 整体排除）时，即使同名进账户 exact 支持项，也不得
		// 合成空协议行绕开目录行的资格判定。
		env.exec(t, `INSERT INTO models
			(id, vendor_code, public_model, upstream_model, scope, status, supported_endpoint_modes_json, release_date, created_at, updated_at)
			VALUES ('mod-fixture-audio-guard', 'gpt', 'audio-guard-x', 'audio-guard-x', 'builtin', 'active',
			'["audio_speech"]', '2026-01-01', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')
			ON CONFLICT (id) DO UPDATE SET vendor_code = EXCLUDED.vendor_code, public_model = EXCLUDED.public_model,
			upstream_model = EXCLUDED.upstream_model, scope = EXCLUDED.scope, status = EXCLUDED.status,
			supported_endpoint_modes_json = EXCLUDED.supported_endpoint_modes_json, release_date = EXCLUDED.release_date,
			shutdown_date = EXCLUDED.shutdown_date, catalog_visible = EXCLUDED.catalog_visible,
			catalog_order = EXCLUDED.catalog_order, created_at = EXCLUDED.created_at, updated_at = EXCLUDED.updated_at`)
		env.seedSupportItem(t, accountID, "audio-guard-x")
		code, payload := env.do(t, http.MethodGet, base+"/test-options", "")
		if code != http.StatusOK {
			t.Fatalf("audio 守卫状态码：%d %v", code, payload)
		}
		if _, ok := testOptionModesByID(t, payload)["audio-guard-x"]; ok {
			t.Fatalf("audio 目录行不应进入对话测试候选：%v", payload)
		}
		code, payload = env.do(t, http.MethodGet, base+"/test-options/models/audio-guard-x", "")
		if code != http.StatusBadRequest || !strings.Contains(payload["message"].(string), "模型不在当前账户供应商可用目录中") {
			t.Fatalf("audio 目录行应保持拒绝：%d %v", code, payload)
		}
	})

	t.Run("POST /test 投递目录外模型", func(t *testing.T) {
		code, payload := env.do(t, http.MethodPost, base+"/test",
			`{"model":"`+customManualTestModel+`","testEndpointMode":"chat_json"}`)
		if code != http.StatusAccepted {
			t.Fatalf("目录外模型投递状态码：%d %v", code, payload)
		}
		data := dataMap(t, payload)
		if data["model"] != customManualTestModel || data["testEndpointMode"] != "chat_json" {
			t.Fatalf("任务选择不一致：%v", data)
		}
		taskID := data["id"].(string)
		if got := env.queryCell(t, `SELECT model FROM account_test_tasks WHERE id = ?`, taskID); got != customManualTestModel {
			t.Fatalf("任务行 model = %q", got)
		}
	})
}

func TestCustomModelManualTestDraft(t *testing.T) {
	env, adminID, accountID := w2DispatchEnv(t, true)
	groupID := "grp-default-" + adminID
	body := customModelDraftBody(groupID)
	base := "/__aisys__/api/accounts"

	t.Run("test-draft-options 并入草稿 exact 支持项", func(t *testing.T) {
		code, payload := env.do(t, http.MethodPost, base+"/test-draft-options", `{`+body+`}`)
		if code != http.StatusOK {
			t.Fatalf("test-draft-options 状态码：%d %v", code, payload)
		}
		modesByID := testOptionModesByID(t, payload)
		if _, ok := modesByID[customManualTestModel]; !ok {
			t.Fatalf("草稿目录外 exact 支持项应进入候选：%v", modesByID)
		}
		if _, ok := modesByID["deepseek-v4-*"]; ok {
			t.Fatalf("草稿 prefix 模式不应进入候选：%v", modesByID)
		}
	})

	t.Run("POST /test-draft 投递目录外模型", func(t *testing.T) {
		code, payload := env.do(t, http.MethodPost, base+"/test-draft",
			`{"model":"`+customManualTestModel+`",`+body+`}`)
		if code != http.StatusAccepted {
			t.Fatalf("test-draft 目录外模型状态码：%d %v", code, payload)
		}
		data := dataMap(t, payload)
		if data["model"] != customManualTestModel {
			t.Fatalf("草稿任务模型不一致：%v", data)
		}
		if got := env.queryCell(t, `SELECT model FROM account_test_tasks WHERE id = ?`, data["id"].(string)); got != customManualTestModel {
			t.Fatalf("草稿任务行 model = %q", got)
		}
		// 草稿未声明的目录外模型仍 400。
		code, payload = env.do(t, http.MethodPost, base+"/test-draft", `{"model":"no-such-model",`+body+`}`)
		if code != http.StatusBadRequest || !strings.Contains(payload["message"].(string), "模型不在当前账户供应商可用目录中") {
			t.Fatalf("未声明模型应 400：%d %v", code, payload)
		}
	})

	t.Run("prefix 目标映射的草稿可测试且候选不含 prefix 模式", func(t *testing.T) {
		// 前端草稿载荷携带完整支持项（exact + prefix），映射目标引用 prefix 项时
		// 不再被目标断言误拒；人工测试候选仍只取 exact 项（prefix 不是具体模型）。
		mappingBody := `"account":{"providerCode":"gpt",` +
			`"name":"映射草稿","type":"api_key","groupId":"` + groupID + `",` +
			`"credentials":{"api_key":"sk-draft-123456","base_url":"https://api.openai.com/v1"},` +
			`"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"},` +
			`{"model":"deepseek-v4-*","matchMode":"prefix"}],` +
			`"healthCheckModel":"gpt-4o-mini","healthCheckEndpointMode":"chat_json",` +
			`"modelMappings":[{"sourceModel":"alias-*","sourceMatchMode":"prefix",` +
			`"sourceEndpointFamily":"chat_completions","targetSupportedModel":"deepseek-v4-*",` +
			`"targetEndpointFamily":"chat_completions","enabled":true}]}`
		code, payload := env.do(t, http.MethodPost, base+"/test-draft-options", `{`+mappingBody+`}`)
		if code != http.StatusOK {
			t.Fatalf("prefix 目标映射草稿状态码：%d %v", code, payload)
		}
		modesByID := testOptionModesByID(t, payload)
		if _, ok := modesByID["deepseek-v4-*"]; ok {
			t.Fatalf("prefix 模式不应进入草稿候选：%v", modesByID)
		}
		if _, ok := modesByID["gpt-4o-mini"]; !ok {
			t.Fatalf("草稿检查模型应保底返回：%v", modesByID)
		}
		code, payload = env.do(t, http.MethodPost, base+"/test-draft", `{"model":"gpt-4o-mini",`+mappingBody+`}`)
		if code != http.StatusAccepted {
			t.Fatalf("prefix 目标映射草稿投递状态码：%d %v", code, payload)
		}
		// 草稿信封必须同时携带 v27 目标键与旧 upstream 镜像：新 worker 按目标
		// 键解析，滚动升级中的旧 worker 仍能读到映射。
		taskID := dataMap(t, payload)["id"].(string)
		sealed := env.queryCell(t, `SELECT draft_account_encrypted FROM account_test_tasks WHERE id = ?`, taskID)
		var draft TestDraftSnapshot
		if err := DecryptJSON(testSecret, sealed, &draft); err != nil {
			t.Fatalf("草稿解密失败：%v", err)
		}
		if len(draft.ModelMappings) != 1 {
			t.Fatalf("草稿映射数量=%d", len(draft.ModelMappings))
		}
		mapping := draft.ModelMappings[0]
		if mapping.SourceModel != "alias-*" || mapping.SourceMatchMode != "prefix" ||
			mapping.TargetSupportedModel != "deepseek-v4-*" ||
			mapping.TargetEndpointFamily != "chat_completions" ||
			mapping.UpstreamModel != "deepseek-v4-*" ||
			mapping.UpstreamEndpointFamily != "chat_completions" {
			t.Fatalf("草稿映射 v27/旧键镜像不一致：%+v", mapping)
		}
	})

	t.Run("saved 账户草稿分支同样放行目录外模型", func(t *testing.T) {
		// POST /accounts/{id}/test 携带草稿载荷走 manualTestCapabilitiesContextFromDraft：
		// 支持项事实源是表单草稿而非已保存账户行。
		code, payload := env.do(t, http.MethodPost, base+"/"+accountID+"/test",
			`{"model":"`+customManualTestModel+`",`+body+`}`)
		if code != http.StatusAccepted {
			t.Fatalf("saved 草稿分支目录外模型状态码：%d %v", code, payload)
		}
		if data := dataMap(t, payload); data["model"] != customManualTestModel {
			t.Fatalf("saved 草稿分支模型不一致：%v", data)
		}
	})
}

// TestCustomModelManualTestImageDraftConnection 覆盖图像域连接测试草稿的目录
// 门禁：连接测试不调用模型（AI账户检查模型与人工测试设计 §5/§14），显式
// images_json 只按域 lane 校验，不能因检查模型是目录外自定义图像模型而被
// 「未被模型目录证实支持 Images API」拒绝。修复前该草稿在 prepare 链 400。
func TestCustomModelManualTestImageDraftConnection(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	access := AccessScope{ViewerID: adminID, IsAdmin: true}
	draft, err := env.store.prepareAccountDraftTestSnapshot(context.Background(), &TestDraftAccountInput{
		ProviderCode:            "gpt",
		CapabilityDomain:        "image",
		Name:                    "目录外图像草稿",
		GroupID:                 "grp-default-" + adminID,
		Credentials:             Credentials{"api_key": "sk-image-draft", "base_url": "https://api.openai.com/v1"},
		SupportedModels:         []string{"custom-image-x"},
		HealthCheckModel:        "custom-image-x",
		HealthCheckEndpointMode: "images_json",
	}, access, "")
	if err != nil {
		t.Fatalf("目录外图像模型连接测试草稿应放行：%v", err)
	}
	if draft.HealthCheckModel != "custom-image-x" || draft.HealthCheckEndpointMode != "images_json" {
		t.Fatalf("检查模型/形态不符：%q %q", draft.HealthCheckModel, draft.HealthCheckEndpointMode)
	}
	if kind := accountstest.ManualTestKind(manualTestCapabilitiesContextFromDraft(draft)); kind != capabilitydomain.TestKindConnection {
		t.Fatalf("图像草稿 testKind 应为 connection：%s", kind)
	}
}

// TestCustomModelDraftConnectionHealthModelSkipsPrefix 锁定草稿连接测试的模型
// 派生：检查模型缺省时取首个 exact 具体项，prefix 通配项不参与；纯通配草稿
// 没有 exact 锚点，与保存链同口径拒绝，避免把 `foo-*` 发给上游。
func TestCustomModelDraftConnectionHealthModelSkipsPrefix(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	access := AccessScope{ViewerID: adminID, IsAdmin: true}

	draft, err := env.store.prepareAccountDraftTestSnapshot(context.Background(), &TestDraftAccountInput{
		ProviderCode:            "gpt",
		CapabilityDomain:        "image",
		Name:                    "prefix 优先图像草稿",
		GroupID:                 "grp-default-" + adminID,
		Credentials:             Credentials{"api_key": "sk-image-draft", "base_url": "https://api.openai.com/v1"},
		SupportedModels:         []string{"custom-image-*", "custom-image-exact"},
		HealthCheckEndpointMode: "images_json",
	}, access, "")
	if err != nil {
		t.Fatalf("连接测试草稿应放行：%v", err)
	}
	if draft.HealthCheckModel != "custom-image-exact" {
		t.Fatalf("连接测试草稿应跳过 prefix 取 exact 锚点：%q", draft.HealthCheckModel)
	}

	_, err = env.store.prepareAccountDraftTestSnapshot(context.Background(), &TestDraftAccountInput{
		ProviderCode:            "gpt",
		CapabilityDomain:        "image",
		Name:                    "纯通配图像草稿",
		GroupID:                 "grp-default-" + adminID,
		Credentials:             Credentials{"api_key": "sk-image-draft", "base_url": "https://api.openai.com/v1"},
		SupportedModels:         []string{"custom-image-*"},
		HealthCheckEndpointMode: "images_json",
	}, access, "")
	if err == nil || !strings.Contains(err.Error(), "纯通配集合不允许保存") {
		t.Fatalf("纯通配连接测试草稿应拒绝：%v", err)
	}

	_, err = env.store.prepareAccountDraftTestSnapshot(context.Background(), &TestDraftAccountInput{
		ProviderCode:            "gpt",
		CapabilityDomain:        "image",
		Name:                    "显式 prefix 检查模型草稿",
		GroupID:                 "grp-default-" + adminID,
		Credentials:             Credentials{"api_key": "sk-image-draft", "base_url": "https://api.openai.com/v1"},
		SupportedModels:         []string{"custom-image-*", "custom-image-exact"},
		HealthCheckModel:        "custom-image-*",
		HealthCheckEndpointMode: "images_json",
	}, access, "")
	if err == nil || !strings.Contains(err.Error(), "不能使用 prefix 通配项") {
		t.Fatalf("显式 prefix 检查模型应拒绝：%v", err)
	}
}
