package accounts

// AI 账户能力域拆分 M2 服务端统一保存规则（A2）行为级测试（T4，计划
// §服务端统一校验；D6 三集合已废除，声明集严格 ⊆ 域允许集全链路强制）：
//   - 创建 ⊆ allowed 正/负例（矩阵外组合拒绝、默认集按域、健康检查默认落值）；
//   - 编辑严格声明校验（显式数组含域外值拒绝、域内缩小按普通编辑放行、
//     modes 未携带不重置、删键按域默认集重置且重置结果 ⊆ 域允许集（BUG-0323
//     根治后按域默认集恒域内）、域不可变、显式 null/空数组文案不变、gemini
//     chat 对话能力）；
//   - 克隆契约（404/403/域不等/回显）；
//   - 导入严格校验（混合包冲突 + 预览回显推导域 + 执行落域）；
//   - 批量同域整批拒绝 + 越界整批 400；
//   - 导出 domain 过滤映射。

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// accountscoreDefaultForTest 是门面 preset 到 accountscore 按域默认集的测试桥
// （OAuth 退场与账户类型维度删除后，写侧上下文只由 providerCode + preset 决定）。
func accountscoreDefaultForTest(providerCode, preset string) []string {
	return accountscore.DefaultEndpointModesForDomain(accountscore.CapabilityDomainChat, providerCode, preset)
}

// m2SeedProvider 种一个 vendors 行 + 归属默认分组（gpt 之外的域矩阵供应商）。
// profile/协议身份已由 registry 派生（providers / provider_protocol_profiles
// 壳表已退役），夹具只落 vendors 行与归属默认分组。
func m2SeedProvider(t *testing.T, env *testEnv, ownerID, code string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	// vendors 行（设计 §9.1）：创建链 vendor 归属校验按 vendors 表判定。
	env.exec(t, `INSERT INTO vendors (id, code, name, enabled, created_at, updated_at)
		VALUES (?, ?, ?, 1, ?, ?)
		ON CONFLICT DO NOTHING`, "ven-"+code, code, code, now, now)
	env.exec(t, `INSERT INTO groups (id, system_account_id, name, enabled, is_default, group_type, created_at, updated_at)
		VALUES (?, ?, ?, 1, 1, 'personal', ?, ?)
		ON CONFLICT DO NOTHING`, "grp-"+code+"-"+ownerID, ownerID, "默认分组-"+code, now, now)
}

// m2SeedAccountWithModes 直插一个带指定 modes 的存量账户（遗留混合账户夹具）。
func m2SeedAccountWithModes(t *testing.T, env *testEnv, id, ownerID, name string, modes []string) {
	t.Helper()
	credentials := Credentials{"api_key": "sk-mixed-" + id, "base_url": "https://api.openai.com/v1"}
	if modes != nil {
		credentials["supported_endpoint_modes"] = anyStrings(modes)
	}
	sealed, err := EncryptJSON(testSecret, credentials)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	// B4 W2：profile 列停写——直插行落空串，与 API 创建行的批量签名键一致。
	// v27：检查模型是支持项引用。
	checkModelID := env.seedSupportItem(t, id, "gpt-4o-mini")
	env.exec(t, `INSERT INTO accounts (id, system_account_id, vendor_code, connection_driver_code,
		name, account_type, status, credentials_encrypted, credential_mask,
		health_check_supported_model_id, created_at, updated_at)
		VALUES (?, ?, 'gpt', 'gpt', ?, 'api_key', 'active', ?, 'sk-***', ?, ?, ?)`,
		id, ownerID, name, sealed, checkModelID, now, now)
}

// m2SeedDomainAccountWithModes 直插一个指定供应商档案与能力域的存量账户
// （M2 删键默认集用例夹具；与 m2SeedAccountWithModes 同款直插手法，绕过写
// 校验构造任意域 × 供应商组合）。
func m2SeedDomainAccountWithModes(t *testing.T, env *testEnv, id, ownerID, name, providerCode, profileID, domain string, modes []string) {
	t.Helper()
	credentials := Credentials{"api_key": "sk-domain-" + id, "base_url": "https://upstream.example.com/v1"}
	if modes != nil {
		credentials["supported_endpoint_modes"] = anyStrings(modes)
	}
	sealed, err := EncryptJSON(testSecret, credentials)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	// 账户身份取 vendor_code + connection_driver_code（设计 §2.1）：真实厂商
	// 两列同值，generic 语义落 NULL + generic_http。v27：检查模型是支持项引用。
	vendor, driver := downstreamTestVendorIdentity(providerCode)
	checkModelID := env.seedSupportItem(t, id, "m-default")
	env.exec(t, `INSERT INTO accounts (id, system_account_id, vendor_code, connection_driver_code,
		name, account_type, status, credentials_encrypted, credential_mask,
		health_check_supported_model_id, capability_domain, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 'api_key', 'active', ?, 'sk-***', ?, ?, ?, ?)`,
		id, ownerID, vendor, driver, name, sealed, checkModelID, domain, now, now)
}

// downstreamTestVendorIdentity 把 provider 语义映射为账户身份列（设计 §2.1）。
func downstreamTestVendorIdentity(providerCode string) (any, string) {
	return providerCode, providerCode
}

// m2ConnectionContractByProvider 是 B1 断点批夹具的 provider → (连接 preset,
// 合法 base URL) 映射（registry §1.1 同词表；媒体 preset 用根路径 suffix）。
var m2ConnectionContractByProvider = map[string]struct {
	preset  string
	baseURL string
}{
	"gpt":        {"gpt_openai_v1", "https://api.openai.com/v1"},
	"xai":        {"xai_openai_v1", "https://api.x.ai/v1"},
	"deepseek":   {"deepseek_openai_v1", "https://api.deepseek.com"},
	"anthropic":  {"anthropic_v1", "https://api.anthropic.com/v1"},
	"gemini":     {"gemini_native_v1beta", "https://generativelanguage.googleapis.com/v1beta"},
	"glm":        {"glm_general_openai_v1", "https://open.bigmodel.cn/api/paas/v4"},
	"minimax":    {"minimax_media", "https://api.minimax.chat"},
	"volcengine": {"volcengine_ark", "https://ark.cn-beijing.volces.com"},
	"qwen":       {"qwen_dashscope", "https://dashscope.aliyuncs.com/compatible-mode/v1"},
}

// m2CreateBody 构造 POST /accounts 负载（账户唯一形态：providerCode +
// capabilityDomain + protocolFamily + 单连接 baseUrl + API Key）。端点形态
// 与健康检查三件套由服务端按 preset/域自动派生，载荷不再提交连接集合、
// 检查形态或账户类型；credentials 内的 supported_endpoint_modes 仅为历史
// 测试输入（chat 由写侧允许集覆写，五域剥键），不再是可声明的入参。
func m2CreateBody(name, provider, profileID, accountType, domain string, credentials map[string]any, modes []string) string {
	body := map[string]any{
		"providerCode":    provider,
		"name":            name,
		"credentials":     credentials,
		"supportedModels": testSupportModelObjects("m-default"),
		"status":          "active",
	}
	if domain != "" {
		body["capabilityDomain"] = domain
	}
	if modes != nil {
		list := []any{}
		for _, mode := range modes {
			list = append(list, mode)
		}
		body["credentials"].(map[string]any)["supported_endpoint_modes"] = list
	}
	preset, baseURL := "gpt_openai_v1", "https://api.openai.com/v1"
	if contract, ok := m2ConnectionContractByProvider[provider]; ok {
		preset, baseURL = contract.preset, contract.baseURL
		// gemini OpenAI Chat 档案按 profileID 覆写连接契约（registry preset
		// gemini_openai_chat_v1beta，suffix /v1beta/openai）。
		if provider == "gemini" && profileID == geminiOpenAIChatV1BetaProfileID {
			preset, baseURL = "gemini_openai_chat_v1beta", "https://generativelanguage.googleapis.com/v1beta/openai"
		}
	}
	if family, ok := contracts.ProtocolFamilyForPreset(preset); ok {
		body["protocolFamily"] = family
	}
	body["baseUrl"] = baseURL
	body["healthCheckModel"] = "m-default"
	raw, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// m2AccountModes 解密库内凭据并返回 supported_endpoint_modes。
func m2AccountModes(t *testing.T, env *testEnv, accountID string) []string {
	t.Helper()
	sealed := env.queryCell(t, `SELECT credentials_encrypted FROM accounts WHERE id = ?`, accountID)
	credentials := Credentials{}
	if err := DecryptJSON(testSecret, sealed, &credentials); err != nil {
		t.Fatal(err)
	}
	return credentialEndpointModes(credentials)
}

func m2Message(payload map[string]any) string {
	if message, ok := payload["message"].(string); ok {
		return message
	}
	return ""
}

func TestM2CreateCapabilityDomainContract(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	m2SeedProvider(t, env, adminID, "anthropic")
	m2SeedProvider(t, env, adminID, "volcengine")
	m2SeedProvider(t, env, adminID, "gemini")
	m2SeedProvider(t, env, adminID, "gemini")
	m2SeedProvider(t, env, adminID, "deepseek")
	m2SeedProvider(t, env, adminID, "xai")

	apiKeyCredentials := func() map[string]any {
		return map[string]any{"api_key": "sk-live-m2-" + strings.ToLower(t.Name()), "base_url": "https://api.openai.com/v1"}
	}

	// chat 缺省（域与 modes 都缺省）= 现行行为逐项不变（openai 族现行默认
	// 本就域内，BUG-0323 根治口径下逐项 pin）。
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-chat-absent", "gpt", "prof-gpt", "api_key", "", apiKeyCredentials(), nil))
	if code != http.StatusCreated {
		t.Fatalf("chat 缺省创建应 201：%d %v", code, payload)
	}
	chatID := dataMap(t, payload)["id"].(string)
	if domain := env.queryCell(t, `SELECT capability_domain FROM accounts WHERE id = ?`, chatID); domain != "chat" {
		t.Fatalf("缺省域应落 chat：%s", domain)
	}
	// 协议单选：缺省协议 = preset 首个声明面（Chat Completions），默认集即该
	// 协议能力集（chat 对）。
	if modes := m2AccountModes(t, env, chatID); !unorderedStringListEqual(modes, []string{"chat_json", "chat_sse"}) {
		t.Fatalf("chat 缺省默认集应与现行一致：%v", modes)
	}
	if mode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, chatID); mode != "chat_sse" {
		// 协议单选后健康检查形态自动派生：chat 域流式优先 chat_sse。
		t.Fatalf("chat 域健康检查默认应为 chat_sse：%s", mode)
	}

	// 显式 chat 域等价缺省。
	code, _ = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-chat-explicit", "gpt", "prof-gpt", "api_key", "chat", apiKeyCredentials(), nil))
	if code != http.StatusCreated {
		t.Fatalf("显式 chat 域创建应 201：%d", code)
	}

	// 非法域 400「能力域无效」。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-bogus-domain", "gpt", "prof-gpt", "api_key", "bogus", apiKeyCredentials(), nil))
	if code != http.StatusBadRequest || m2Message(payload) != "能力域无效" {
		t.Fatalf("非法域应 400 能力域无效：%d %v", code, payload)
	}

	// video 域：显式四值组 + 健康检查默认 video_create。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-video-explicit", "gpt", "prof-gpt", "api_key", "video", apiKeyCredentials(),
			[]string{"video_create", "video_get", "video_content", "video_cancel"}))
	if code != http.StatusCreated {
		t.Fatalf("gpt video 创建应 201：%d %v", code, payload)
	}
	videoID := dataMap(t, payload)["id"].(string)
	if domain := env.queryCell(t, `SELECT capability_domain FROM accounts WHERE id = ?`, videoID); domain != "video" {
		t.Fatalf("video 域应落列：%s", domain)
	}
	// 2026-11-21 五域退役（AI账户上游接口能力设计 §3）：五域创建提交的
	// supported_endpoint_modes 被剥离，落库凭据无键（声明面退役回归钉）。
	if modes := m2AccountModes(t, env, videoID); len(modes) != 0 {
		t.Fatalf("video 域提交 modes 应被剥离（凭据无键）：%v", modes)
	}
	if mode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, videoID); mode != "video_create" {
		t.Fatalf("video 域健康检查默认应为 video_create：%s", mode)
	}

	// video 域 modes 缺省 → 按域默认集（volcengine 词表含视频四值组）。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-video-absent", "volcengine", volcengineOpenAIV1ProfileID, "api_key", "video",
			map[string]any{"api_key": "ak-volc-m2", "base_url": "https://ark.example.com/api/v3"}, nil))
	if code != http.StatusCreated {
		t.Fatalf("volcengine video 缺省 modes 创建应 201：%d %v", code, payload)
	}
	volcVideoID := dataMap(t, payload)["id"].(string)
	// 五域退役：创建不按 DefaultEndpointModesForDomain 播种默认集，凭据无键。
	if modes := m2AccountModes(t, env, volcVideoID); len(modes) != 0 {
		t.Fatalf("video 域缺省不应播种声明集（凭据无键）：%v", modes)
	}

	// audio 域 modes 缺省 → audio_speech。
	// B1 断点批（§1.1 组合表）：volcengine_ark 无 audio 域，audio 缺省 modes 臂
	// 改走 gpt（gpt_openai_v1 audio lane 注册 audio_speech），断言语义不变。
	code, _ = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-audio-absent", "gpt", "prof-gpt", "api_key", "audio",
			map[string]any{"api_key": "ak-volc-m2", "base_url": "https://api.openai.com/v1"}, nil))
	if code != http.StatusCreated {
		t.Fatalf("volcengine audio 创建应 201：%d", code)
	}

	// chat 域 modes 缺省 → 按域默认集播种（BUG-0323 已根治：媒体优先供应商
	// 现行缺省 video_get 不在对话域，缺省落词表内基础对话对，声明 ⊆ chat
	// 允许集，不再与严格校验冲突 400）。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-volc-chat-absent", "volcengine", volcengineOpenAIV1ProfileID, "api_key", "chat",
			map[string]any{"api_key": "ak-volc-m2", "base_url": "https://ark.example.com/api/v3"}, nil))
	if code != http.StatusCreated {
		t.Fatalf("volcengine chat 缺省 modes 创建应 201：%d %v", code, payload)
	}
	if modes := m2AccountModes(t, env, dataMap(t, payload)["id"].(string)); !unorderedStringListEqual(modes, []string{"chat_json", "chat_sse"}) {
		t.Fatalf("volcengine chat 缺省 modes 应播种词表内基础对话对：%v", modes)
	}

	// image 域 modes 缺省 → images_json + 健康检查 images_json。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-image-absent", "gpt", "prof-gpt", "api_key", "image", apiKeyCredentials(), nil))
	if code != http.StatusCreated {
		t.Fatalf("gpt image 创建应 201：%d %v", code, payload)
	}
	imageID := dataMap(t, payload)["id"].(string)
	// 五域退役：image 域缺省不播种声明集，凭据无键；检查形态按域默认落值。
	if modes := m2AccountModes(t, env, imageID); len(modes) != 0 {
		t.Fatalf("image 域缺省不应播种声明集（凭据无键）：%v", modes)
	}
	if mode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, imageID); mode != "images_json" {
		t.Fatalf("image 域健康检查默认应为 images_json：%s", mode)
	}

	// 矩阵外组合：allowed 为空 → 「{供应商} 不支持{域}账户」。
	// volcengine+image 2026-10-17 随矩阵开通（ark /api/v3/images/generations
	// 实测取证），原「volcengine 不支持图像账户」400 转为创建成功：modes 缺省
	// → 图像域默认集 images_json + 健康检查 images_json。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-volc-image", "volcengine", volcengineOpenAIV1ProfileID, "api_key", "image",
			map[string]any{"api_key": "ak-volc-m2", "base_url": "https://ark.example.com/api/v3"}, nil))
	if code != http.StatusCreated {
		t.Fatalf("volcengine image 创建应 201（矩阵已开通图像域）：%d %v", code, payload)
	}
	volcImageID := dataMap(t, payload)["id"].(string)
	// 五域退役：image 域缺省不播种声明集，凭据无键。
	if modes := m2AccountModes(t, env, volcImageID); len(modes) != 0 {
		t.Fatalf("volcengine image 域缺省不应播种声明集（凭据无键）：%v", modes)
	}
	if mode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, volcImageID); mode != "images_json" {
		t.Fatalf("volcengine image 域健康检查默认应为 images_json：%s", mode)
	}
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-anthropic-video", "anthropic", "profile_anthropic_v1", "api_key", "video",
			map[string]any{"api_key": "sk-ant-m2", "base_url": "https://api.anthropic.com"}, []string{"messages_json"}))
	// 连接集合校验前置（§8 连接集合先于域允许集）：anthropic_v1 预设与 video
	// 域组合不在 registry 允许表 → connection_capability_unsupported（域拒绝
	// 语义由同一组合门承载）。
	if code != http.StatusBadRequest || !strings.Contains(m2Message(payload), "协议无效") {
		t.Fatalf("anthropic+video 应 400 协议无效：%d %v", code, payload)
	}

	// 矩阵收紧格（2026-10-12 裁决：矩阵标「—」的格一律拒绝）：
	// deepseek（openai 档案）+ video → 400（词表交集非空但矩阵拒绝）。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-deepseek-video", "deepseek", deepSeekOpenAIV1ProfileID, "api_key", "video", apiKeyCredentials(),
			[]string{"video_create", "video_get", "video_content", "video_cancel"}))
	// 连接集合校验前置（§8）：deepseek_openai_v1 预设 × video 域组合不在
	// registry 允许表 → connection_capability_unsupported。
	if code != http.StatusBadRequest || !strings.Contains(m2Message(payload), "协议无效") {
		t.Fatalf("deepseek+video 应 400 协议无效：%d %v", code, payload)
	}
	// deepseek（openai 档案）+ chat 矩阵内正值 → 201（modes 缺省 = 现行默认）。
	code, _ = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-deepseek-chat", "deepseek", deepSeekOpenAIV1ProfileID, "api_key", "chat", apiKeyCredentials(), nil))
	if code != http.StatusCreated {
		t.Fatalf("deepseek+chat 应 201：%d", code)
	}
	// xai + audio → 400（音频待契约回填后随矩阵更新开通）。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-xai-audio", "xai", xaiOpenAIV1ProfileID, "api_key", "audio", apiKeyCredentials(),
			[]string{"audio_speech"}))
	// xai_openai_v1 预设 × audio 域组合不在 registry 允许表 → connection_
	// capability_unsupported（音频待契约回填后随矩阵更新开通）。
	if code != http.StatusBadRequest || !strings.Contains(m2Message(payload), "协议无效") {
		t.Fatalf("xai+audio 应 400 协议无效：%d %v", code, payload)
	}
	// xai + video 矩阵内正值 → 201。
	code, _ = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-xai-video", "xai", xaiOpenAIV1ProfileID, "api_key", "video", apiKeyCredentials(),
			[]string{"video_create", "video_get", "video_content", "video_cancel"}))
	if code != http.StatusCreated {
		t.Fatalf("xai+video 应 201：%d", code)
	}
	// gemini（OpenAI Chat 档案）+ video → 400（媒体能力挂 native 档案）。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-gemini-openai-video", "gemini", geminiOpenAIChatV1BetaProfileID, "api_key", "video", apiKeyCredentials(),
			[]string{"video_create", "video_get", "video_content", "video_cancel"}))
	// gemini_openai_chat_v1beta 预设 × video 域组合不在 registry 允许表
	// （媒体能力挂 native 档案）→ connection_capability_unsupported。
	if code != http.StatusBadRequest || !strings.Contains(m2Message(payload), "协议无效") {
		t.Fatalf("gemini openai-chat+video 应 400 协议无效：%d %v", code, payload)
	}
	// gemini（OpenAI Chat 档案）+ chat 矩阵内正值（modes 缺省 = chat 对）→ 201。
	code, _ = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-gemini-openai-chat", "gemini", geminiOpenAIChatV1BetaProfileID, "api_key", "chat", apiKeyCredentials(), nil))
	if code != http.StatusCreated {
		t.Fatalf("gemini openai-chat+chat 应 201：%d", code)
	}
	// gemini native + video 矩阵内正值 → 201 + 健康检查默认 video_create。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-gemini-native-video", "gemini", "profile_gemini_native_v1beta", "api_key", "video",
			map[string]any{"api_key": "AIza-m2-video", "base_url": "https://generativelanguage.googleapis.com"},
			[]string{"video_create", "video_get", "video_content", "video_cancel"}))
	if code != http.StatusCreated {
		t.Fatalf("gemini native+video 应 201：%d %v", code, payload)
	}
	if mode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, dataMap(t, payload)["id"].(string)); mode != "video_create" {
		t.Fatalf("gemini native video 健康检查默认应为 video_create：%s", mode)
	}

	// 端点形态声明面退役：chat 域提交的 modes 被允许集覆盖，不参与校验。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-audio-v8a", "gpt", "prof-gpt", "api_key", "audio", apiKeyCredentials(),
			[]string{"audio_transcription_json", "realtime_session"}))
	if code != http.StatusCreated {
		t.Fatalf("音频域声明短转写+实时会话应 201（五域声明面退役，提交键剥离不校验）：%d %v", code, payload)
	}

	// gemini chat 域必须至少一种对话能力（既有 assertGeminiEndpointModesCompatible）。
	geminiCredentials := func() map[string]any {
		return map[string]any{"api_key": "AIza-m2", "base_url": "https://generativelanguage.googleapis.com"}
	}
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-gemini-chat", "gemini", "profile_gemini_native_v1beta", "api_key", "chat",
			geminiCredentials(), []string{"generate_content_json", "count_tokens"}))
	if code != http.StatusCreated {
		t.Fatalf("gemini chat 创建应 201：%d %v", code, payload)
	}
}

// TestM2ChatDomainLegacyDefaultsPin 把 chat 域默认集按 BUG-0323 根治口径钉住：
// 现行默认本就域内的供应商（gpt 族/gemini/anthropic/glm）与现行归一化缺省
// 逐项全等；媒体优先供应商（volcengine/qwen）改为域内断言——缺省恒 ⊆
// chat 域允许集，volcengine/qwen 落词表内基础对话对。
func TestM2ChatDomainLegacyDefaultsPin(t *testing.T) {
	contexts := []struct {
		name         string
		providerCode string
		preset       string
	}{
		{name: "gpt api_key", providerCode: "gpt", preset: contracts.PresetGPTOpenAIV1},
		{name: "anthropic api_key", providerCode: "anthropic", preset: contracts.PresetAnthropicV1},
		{name: "deepseek anthropic", providerCode: "deepseek", preset: contracts.PresetDeepSeekAnthropicV1},
		{name: "glm openai", providerCode: "glm", preset: contracts.PresetGLMGeneralOpenAIV1},
		{name: "glm anthropic", providerCode: "glm", preset: contracts.PresetGLMCodingAnthropicV1},
		{name: "gemini native", providerCode: "gemini", preset: contracts.PresetGeminiNativeV1Beta},
		{name: "xai api_key", providerCode: "xai", preset: contracts.PresetXAIOpenAIV1},
		// minimax 不进本对照：其 chat 域被矩阵门关闭（计划矩阵 minimax 行
		// chat = ✗），DefaultEndpointModesForDomain(chat, minimax) 恒为空集；
		// 其 chat 建户在现状下本就被写侧归一化拒绝（「MiniMax 账户上游接口
		// 能力只支持语音合成 (audio_speech) 或视频生成端点 (video_*)」），无
		// 可失去的成功路径，零变化不受影响。
	}
	for _, tc := range contexts {
		t.Run(tc.name, func(t *testing.T) {
			legacy, err := normalizeEndpointModesForWrite(optionalValue{},
				endpointModeContextOf(EndpointModeDefaultContext{ProviderCode: tc.providerCode, Preset: tc.preset}))
			if err != nil {
				t.Fatalf("现行缺省归一化不应失败：%v", err)
			}
			domainDefault := accountscoreDefaultForTest(tc.providerCode, tc.preset)
			if !stringSlicesEqual(legacy, domainDefault) {
				t.Fatalf("现行默认本就域内，chat 域默认集必须逐项不变：现行=%v 按域=%v", legacy, domainDefault)
			}
		})
	}
	// 媒体优先供应商（BUG-0323 根治口径）：现行默认不含对话值或为全词表并集，
	// 不再逐项 pin 现行值，改为域内断言。volcengine/qwen 现行缺省 video_get
	// 与 chat lane 集交集为空 → 落词表内基础对话对（Volcengine/Qwen
	// EndpointModeValues 均含 chat 对）。
	for _, tc := range []struct {
		name         string
		providerCode string
		preset       string
	}{
		{name: "volcengine", providerCode: "volcengine", preset: contracts.PresetVolcengineArk},
		{name: "qwen", providerCode: "qwen", preset: contracts.PresetQwenDashScope},
	} {
		t.Run(tc.name, func(t *testing.T) {
			domainDefault := accountscoreDefaultForTest(tc.providerCode, tc.preset)
			if !stringSlicesEqual(domainDefault, []string{"chat_json", "chat_sse"}) {
				t.Fatalf("%s chat 默认集应落词表内基础对话对：%v", tc.providerCode, domainDefault)
			}
		})
	}
	// §555 终态：legacy hybrid token 的矩阵行已拆除（B4④ 残留门）——chat 域
	// 允许集与默认集恒空（与「未注册上下文」同类），建户 400。
	if got := accountscore.AllowedEndpointModes(accountscore.CapabilityDomainChat, "hybrid", ""); len(got) != 0 {
		t.Fatalf("hybrid token chat 允许集应为空（矩阵无该行）：%v", got)
	}
	if got := accountscoreDefaultForTest("hybrid", ""); len(got) != 0 {
		t.Fatalf("hybrid token chat 默认集应为空（矩阵无该行）：%v", got)
	}
	// 矩阵关闭格（2026-10-12 裁决）：minimax chat 域的允许集与默认集恒空。
	if got := accountscore.AllowedEndpointModes(accountscore.CapabilityDomainChat, "minimax", contracts.PresetMiniMaxMedia); len(got) != 0 {
		t.Fatalf("minimax chat 允许集应为空（矩阵拒绝）：%v", got)
	}
	if got := accountscoreDefaultForTest("minimax", contracts.PresetMiniMaxMedia); len(got) != 0 {
		t.Fatalf("minimax chat 默认集应为空（矩阵拒绝）：%v", got)
	}
}

func TestM2CloneContract(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	createBodyFor := func(name, domain string) string {
		return m2CreateBody(name, "gpt", "prof-gpt", "api_key", domain,
			map[string]any{"api_key": "sk-clone-source-" + name, "base_url": "https://api.openai.com/v1"},
			func() []string {
				if domain == "video" {
					return []string{"video_create", "video_get", "video_content", "video_cancel"}
				}
				return nil
			}())
	}

	// 源（chat 域）+ 视频域账户各一。
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", createBodyFor("m2-clone-source", ""))
	if code != http.StatusCreated {
		t.Fatalf("源账户创建应 201：%d %v", code, payload)
	}
	sourceID := dataMap(t, payload)["id"].(string)
	code, _ = env.do(t, http.MethodPost, "/__aisys__/api/accounts", createBodyFor("m2-clone-video", "video"))
	if code != http.StatusCreated {
		t.Fatalf("video 源创建应 201：%d", code)
	}

	// clone-context 回显 capabilityDomain。
	code, payload = env.do(t, http.MethodGet, "/__aisys__/api/accounts/"+sourceID+"/clone-context", "")
	if code != http.StatusOK {
		t.Fatalf("clone-context 应 200：%d %v", code, payload)
	}
	if context := dataMap(t, payload); context["capabilityDomain"] != "chat" {
		t.Fatalf("clone-context 应回显源域：%v", context["capabilityDomain"])
	}

	// 正常克隆：目标域 = 源域 → 201。
	clonePayload := map[string]any{
		"providerCode": "gpt",

		"name":            "m2-clone-copy",
		"cloneSourceId":   sourceID,
		"credentials":     map[string]any{"api_key": "sk-clone-copy", "base_url": "https://api.openai.com/v1"},
		"supportedModels": testSupportModelObjects("m-default"),
		"status":          "active",
	}
	raw, _ := json.Marshal(clonePayload)
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts", string(raw))
	if code != http.StatusCreated {
		t.Fatalf("同域克隆应 201：%d %v", code, payload)
	}

	// 域不等 → 400。
	clonePayload["name"] = "m2-clone-mismatch"
	clonePayload["capabilityDomain"] = "video"
	raw, _ = json.Marshal(clonePayload)
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts", string(raw))
	if code != http.StatusBadRequest || m2Message(payload) != "克隆账户能力域必须与源账户一致" {
		t.Fatalf("克隆域不等应 400：%d %v", code, payload)
	}

	// 源不存在 → 404。
	clonePayload["name"] = "m2-clone-missing"
	clonePayload["cloneSourceId"] = "acc-missing"
	delete(clonePayload, "capabilityDomain")
	raw, _ = json.Marshal(clonePayload)
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts", string(raw))
	if code != http.StatusNotFound || m2Message(payload) != "账户不存在" {
		t.Fatalf("克隆源缺失应 404：%d %v", code, payload)
	}

	// 授权实例禁克隆 → 403。
	env.exec(t, `UPDATE accounts SET authorization_instance_source_account_id = 'authz-x' WHERE id = ?`, sourceID)
	clonePayload["name"] = "m2-clone-instance"
	clonePayload["cloneSourceId"] = sourceID
	raw, _ = json.Marshal(clonePayload)
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts", string(raw))
	if code != http.StatusForbidden || m2Message(payload) != "授权实例不能克隆" {
		t.Fatalf("授权实例克隆应 403：%d %v", code, payload)
	}
}

func TestM2ImportCapabilityDomainStrict(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")

	mixedAccount := w2APIKeyAccount("m2-导入混合", "导入分组")
	mixedAccount["credentials"].(map[string]any)["supported_endpoint_modes"] = []any{"chat_json", "video_create"}
	// v3 单协议形态：能力域显式写在账户行，视频域不再经 connections/
	// healthCheck* 旧连接键声明（v3 导入会点名拒绝这些键）。
	videoAccount := w2APIKeyAccount("m2-导入视频", "导入分组")
	videoAccount["capabilityDomain"] = "video"
	// v4 五域行：协议 = 能力域（protocolFace 等于域名，不等于即「协议无效」）。
	videoAccount["protocolFace"] = "video"
	videoAccount["healthCheckModel"] = "gpt-4o-mini"
	absentAccount := w2APIKeyAccount("m2-导入缺省", "导入分组")

	// 预览：旧包混合声明不再触发严格冲突（chat 域写侧统一按允许集覆盖），
	// 推导域仍按声明回显 chat。
	mixedDoc := w2NativeDoc([]map[string]any{mixedAccount}, nil)
	result := w2Preview(t, env, mixedDoc, "", ImportOptions{}, adminID)
	if !result.CanImport {
		t.Fatalf("旧包混合声明应可导入（声明面退役）：%+v", result.Summary)
	}
	item := w2Item(t, result, 0)
	if item.Action != importActionCreate {
		t.Fatalf("混合包条目应 create：%s %s", item.Action, w2Messages(item))
	}
	if item.CapabilityDomain == nil || *item.CapabilityDomain != "chat" {
		t.Fatalf("混合包推导域应回显 chat：%v", item.CapabilityDomain)
	}

	cleanDoc := w2NativeDoc([]map[string]any{videoAccount, absentAccount}, nil)
	preview := w2Preview(t, env, cleanDoc, "", ImportOptions{}, adminID)
	if !preview.CanImport {
		t.Fatalf("纯视频 + 缺省包应可导入：%+v", preview.Accounts)
	}
	videoItem := w2Item(t, preview, 0)
	if videoItem.CapabilityDomain == nil || *videoItem.CapabilityDomain != "video" {
		t.Fatalf("视频包推导域应回显 video：%v", videoItem.CapabilityDomain)
	}
	absentItem := w2Item(t, preview, 1)
	if absentItem.CapabilityDomain == nil || *absentItem.CapabilityDomain != "chat" {
		t.Fatalf("缺省声明推导域应回显 chat：%v", absentItem.CapabilityDomain)
	}

	// 执行：落域 + 按域默认集（执行链经 Store.Create 重验）。
	executed, err := env.store.ExecuteImport(context.Background(), cleanDoc, "", ImportOptions{}, AccessScope{ViewerID: adminID, IsAdmin: true})
	if err != nil {
		t.Fatalf("执行导入不应失败：%v", err)
	}
	if !executed.Imported || executed.Summary.Accounts.Create != 2 {
		t.Fatalf("执行汇总不一致：%+v", executed.Summary)
	}
	videoRowID := *w2Item(t, executed, 0).AccountID
	absentRowID := *w2Item(t, executed, 1).AccountID
	if domain := env.queryCell(t, `SELECT capability_domain FROM accounts WHERE id = ?`, videoRowID); domain != "video" {
		t.Fatalf("导入视频账户应落 video 域：%s", domain)
	}
	// 五域退役：包内 modes 仅用于推域，落库剥离凭据键（历史导入文件兼容）。
	if modes := m2AccountModes(t, env, videoRowID); len(modes) != 0 {
		t.Fatalf("导入视频账户凭据应无声明键：%v", modes)
	}
	if mode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, videoRowID); mode != "video_create" {
		t.Fatalf("导入视频账户健康检查默认应为 video_create：%s", mode)
	}
	if domain := env.queryCell(t, `SELECT capability_domain FROM accounts WHERE id = ?`, absentRowID); domain != "chat" {
		t.Fatalf("缺省导入账户应落 chat 域：%s", domain)
	}
	if modes := m2AccountModes(t, env, absentRowID); !unorderedStringListEqual(modes, []string{"chat_json", "chat_sse"}) {
		t.Fatalf("缺省导入账户应落所选协议（Chat Completions）能力集：%v", modes)
	}
}

func TestM2BatchSameDomain(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	credentials := map[string]any{"api_key": "sk-batch-m2", "base_url": "https://api.openai.com/v1"}
	create := func(name, domain string, modes []string) (string, int64) {
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
			m2CreateBody(name, "gpt", "prof-gpt", "api_key", domain, credentials, modes))
		if code != http.StatusCreated {
			t.Fatalf("创建 %s 应 201：%d %v", name, code, payload)
		}
		data := dataMap(t, payload)
		return data["id"].(string), int64(data["configRevision"].(float64))
	}

	chatA, revisionA := create("m2-batch-a", "", nil)
	chatB, revisionB := create("m2-batch-b", "", nil)
	videoC, _ := create("m2-batch-c", "video", []string{"video_create", "video_get", "video_content", "video_cancel"})
	currentRevision := func(id string) int64 {
		var revision int64
		if err := env.db.QueryRow(`SELECT config_revision FROM accounts WHERE id = $1`, id).Scan(&revision); err != nil {
			t.Fatalf("read revision %s: %v", id, err)
		}
		return revision
	}

	batchBody := func(targets []map[string]any, updates map[string]any) string {
		raw, _ := json.Marshal(map[string]any{"targets": targets, "updates": updates})
		return string(raw)
	}
	target := func(id string, revision int64) map[string]any {
		return map[string]any{"accountId": id, "configRevision": float64(revision)}
	}

	// 同域（chat）支持模型覆盖 → 200（端点形态自动派生，不再是批量覆盖字段）。
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/batch-update",
		batchBody([]map[string]any{target(chatA, revisionA), target(chatB, revisionB)},
			map[string]any{"supportedModels": map[string]any{"enabled": true, "value": []any{map[string]any{"model": "m-default", "matchMode": "exact"}}}}))
	if code != http.StatusOK {
		t.Fatalf("同域批量覆盖应 200：%d %v", code, payload)
	}

	// 跨域整批 → 400「批量编辑仅支持同一能力域的账户」（纯模式覆盖与普通
	// 字段覆盖都拒绝整批）。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts/batch-update",
		batchBody([]map[string]any{target(chatA, currentRevision(chatA)), target(videoC, currentRevision(videoC))},
			map[string]any{"supportedModels": map[string]any{"enabled": true, "value": []any{map[string]any{"model": "m-default", "matchMode": "exact"}}}}))
	if code != http.StatusBadRequest || m2Message(payload) != "批量编辑仅支持同一能力域的账户" {
		t.Fatalf("跨域批量应整批拒绝：%d %v", code, payload)
	}
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts/batch-update",
		batchBody([]map[string]any{target(chatA, currentRevision(chatA)), target(videoC, currentRevision(videoC))},
			map[string]any{"notes": map[string]any{"enabled": true, "value": "批量备注"}}))
	if code != http.StatusBadRequest || m2Message(payload) != "批量编辑仅支持同一能力域的账户" {
		t.Fatalf("跨域普通字段批量应整批拒绝：%d %v", code, payload)
	}

}

func TestM2ExportDomainFilter(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	credentials := func() map[string]any {
		return map[string]any{"api_key": "sk-export-m2", "base_url": "https://api.openai.com/v1"}
	}
	code, _ := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-export-chat", "gpt", "prof-gpt", "api_key", "", credentials(), nil))
	if code != http.StatusCreated {
		t.Fatalf("chat 账户创建应 201：%d", code)
	}
	code, _ = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("m2-export-video", "gpt", "prof-gpt", "api_key", "video", credentials(),
			[]string{"video_create", "video_get", "video_content", "video_cancel"}))
	if code != http.StatusCreated {
		t.Fatalf("video 账户创建应 201：%d", code)
	}

	exportAccounts := func(t *testing.T, filters string) []any {
		t.Helper()
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/export", `{"filters":`+filters+`}`)
		if code != http.StatusOK {
			t.Fatalf("导出应 200：%d %v", code, payload)
		}
		document := dataMap(t, payload)["document"].(map[string]any)
		return document["accounts"].([]any)
	}

	if got := len(exportAccounts(t, `{"domain":"video"}`)); got != 1 {
		t.Fatalf("domain=video 应只导出 1 个账户：%d", got)
	}
	if got := len(exportAccounts(t, `{"domain":"all"}`)); got != 2 {
		t.Fatalf("domain=all 应导出 2 个账户：%d", got)
	}
	if got := len(exportAccounts(t, `{}`)); got != 2 {
		t.Fatalf("缺省 domain 应导出 2 个账户：%d", got)
	}
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/export", `{"filters":{"domain":"bogus"}}`)
	if code != http.StatusBadRequest {
		t.Fatalf("非法 domain 应 400：%d %v", code, payload)
	}
}
