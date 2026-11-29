package accounts

// 模型目录校验域测试（model_catalog_validation.go）：目录命中 / 未命中 /
// 目录异常三条路径，对照归档 account-model-normalization.ts 的断言文案与
// 触发条件逐条标注。B4 ⑥ 起生产端口 AccountModelCatalogReader 已退役，
// 目录断言只读 models 单表；本文件保留测试本地 fake 仅用于历史调用计数
// 断言（当前恒 0），不再注入 Store。
//
// gpt 请求覆盖（service_tier_override / reasoning_effort_override）的目录
// 断言已于 2026-10-18 简化定案删除，本文件的覆盖段改钉写入面协议族值域：
// 形状 + 协议族全集（shared/platform requestoverride），目录未声明档位的值
// 照常保存，运行时才按最终上游模型降级/跳过。

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// ---- fake catalog port（测试本地形状；生产接口已退役） ----

type AccountModelCatalogFact struct {
	Model                     string
	SupportedAPIProtocols     []string
	SupportedServiceTiers     []string
	SupportedReasoningEfforts []string
}

type modelCatalogCall struct {
	providerCode    string
	systemAccountID string
	includeUnpriced bool
}

type fakeAccountModelCatalog struct {
	mu      sync.Mutex
	calls   []modelCatalogCall
	catalog []AccountModelCatalogFact
	err     error
}

func (f *fakeAccountModelCatalog) ListAccountModelCatalog(_ context.Context, providerCode, systemAccountID string, includeUnpriced bool) ([]AccountModelCatalogFact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, modelCatalogCall{providerCode: providerCode, systemAccountID: systemAccountID, includeUnpriced: includeUnpriced})
	if f.err != nil {
		return nil, f.err
	}
	return append([]AccountModelCatalogFact{}, f.catalog...), nil
}

func (f *fakeAccountModelCatalog) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeAccountModelCatalog) lastCall() modelCatalogCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return modelCatalogCall{}
	}
	return f.calls[len(f.calls)-1]
}

// gpt-4o-mini 目录事实：支持 priority/flex 服务等级与 low/high 思考级别、
// chat_completions + responses 协议。
func gptCatalogFact() AccountModelCatalogFact {
	return AccountModelCatalogFact{
		Model:                     "gpt-4o-mini",
		SupportedAPIProtocols:     []string{"chat_completions", "responses"},
		SupportedServiceTiers:     []string{"priority", "flex"},
		SupportedReasoningEfforts: []string{"low", "high"},
	}
}

func assertValidationError(t *testing.T, err error, message string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected validation error %q, got nil", message)
	}
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("expected *ValidationError, got %T: %v", err, err)
	}
	if validation.Message != message {
		t.Fatalf("error copy: got %q, want %q", validation.Message, message)
	}
}

// ---- 请求覆盖协议族值域（写入面，2026-10-18 简化定案） ----

// requestOverrideNormalize 以给定上下文直连写入面凭据归一化（api_key 形状：
// base_url + 覆盖字段），返回归一化记录供落库值断言。
func requestOverrideNormalize(extra Credentials, context *EndpointModeDefaultContext) (Credentials, error) {
	merged := Credentials{"api_key": "sk-test-0001", "base_url": "https://api.example.com"}
	for key, value := range extra {
		merged[key] = value
	}
	return NormalizeAccountCredentialsForWrite("api_key", merged, context)
}

func TestRequestOverrideFamilyDomainArms(t *testing.T) {
	anthropic := &EndpointModeDefaultContext{ProviderCode: "anthropic", ProtocolCode: "anthropic", ProtocolVersion: "v1"}
	gemini := &EndpointModeDefaultContext{ProviderCode: "gemini", ProtocolCode: "gemini", ProtocolVersion: "v1beta"}
	gpt := w13gOpenAIContext("gpt")

	// anthropic 族：思考级别全集 low..max，xhigh 可配；服务等级为空集，
	// priority 拒绝；default 哨兵（强制标准档）恒可保存。
	normalized, err := requestOverrideNormalize(Credentials{"reasoning_effort_override": "xhigh"}, anthropic)
	if err != nil {
		t.Fatalf("anthropic xhigh 应通过：%v", err)
	}
	if normalized["reasoning_effort_override"] != "xhigh" {
		t.Fatalf("anthropic xhigh 应落库：%v", normalized["reasoning_effort_override"])
	}
	normalized, err = requestOverrideNormalize(Credentials{"service_tier_override": "default"}, anthropic)
	if err != nil {
		t.Fatalf("anthropic default 哨兵应恒可保存：%v", err)
	}
	if normalized["service_tier_override"] != "default" {
		t.Fatalf("anthropic default 应落库：%v", normalized["service_tier_override"])
	}
	if _, err := requestOverrideNormalize(Credentials{"service_tier_override": "priority"}, anthropic); err == nil ||
		err.Error() != "服务等级覆盖无效" {
		t.Fatalf("anthropic 族服务等级为空集，priority 应拒绝：%v", err)
	}

	// gemini 族：思考级别 minimal..high，max 拒绝（不在族集）；服务等级
	// default/priority/flex 可配，bogus 值域拒绝。
	if _, err := requestOverrideNormalize(Credentials{"reasoning_effort_override": "high"}, gemini); err != nil {
		t.Fatalf("gemini high 应通过：%v", err)
	}
	if _, err := requestOverrideNormalize(Credentials{"reasoning_effort_override": "max"}, gemini); err == nil ||
		err.Error() != "思考级别覆盖无效" {
		t.Fatalf("gemini max 不在族集应拒绝：%v", err)
	}
	if _, err := requestOverrideNormalize(Credentials{"service_tier_override": "priority"}, gemini); err != nil {
		t.Fatalf("gemini priority 应通过：%v", err)
	}
	if _, err := requestOverrideNormalize(Credentials{"service_tier_override": "bogus"}, gemini); err == nil ||
		err.Error() != "服务等级覆盖无效" {
		t.Fatalf("gemini bogus 值域应拒绝：%v", err)
	}

	// gpt 供应商天然 openai 族：max 可配（族集含 max，不含 ultra）；turbo/
	// ultra 拒绝。
	if _, err := requestOverrideNormalize(Credentials{"reasoning_effort_override": "max"}, gpt); err != nil {
		t.Fatalf("gpt max 应通过：%v", err)
	}
	if _, err := requestOverrideNormalize(Credentials{"reasoning_effort_override": "ultra"}, gpt); err == nil ||
		err.Error() != "思考级别覆盖无效" {
		t.Fatalf("gpt ultra 应拒绝：%v", err)
	}
	if _, err := requestOverrideNormalize(Credentials{"service_tier_override": "turbo"}, gpt); err == nil ||
		err.Error() != "服务等级覆盖无效" {
		t.Fatalf("gpt turbo 应拒绝：%v", err)
	}

	// 形状臂（族集判定之前）：首尾空白即非法，不 trim 后比对。
	if _, err := requestOverrideNormalize(Credentials{"service_tier_override": " flex"}, gpt); err == nil ||
		err.Error() != "服务等级覆盖无效" {
		t.Fatalf("首部空白应按形状拒绝：%v", err)
	}
	if _, err := requestOverrideNormalize(Credentials{"reasoning_effort_override": "ultra "}, gpt); err == nil ||
		err.Error() != "思考级别覆盖无效" {
		t.Fatalf("尾部空白应按形状拒绝：%v", err)
	}
}

func TestRequestOverrideGeminiInteractionsOnlyGuard(t *testing.T) {
	gemini := &EndpointModeDefaultContext{ProviderCode: "gemini", ProtocolCode: "gemini", ProtocolVersion: "v1beta"}
	// Interactions-only（端点能力显式声明且不含 GenerateContent）+ 覆盖字段
	// → 400，文案逐字保留（守卫自 2026-10-18 起收拢在写入面归一化执行）。
	_, err := requestOverrideNormalize(Credentials{
		"supported_endpoint_modes": []any{"interactions_json", "interactions_sse"},
		"service_tier_override":    "priority",
	}, gemini)
	assertValidationError(t, err, "Interactions-only Gemini 账户不能配置 GenerateContent 请求覆盖")
	// 含 generate_content 形态时不触发守卫，priority 在 gemini 族集内放行。
	if _, err := requestOverrideNormalize(Credentials{
		"supported_endpoint_modes": []any{"generate_content_json"},
		"service_tier_override":    "priority",
	}, gemini); err != nil {
		t.Fatalf("generate_content 形态不应触发守卫：%v", err)
	}
	// 无覆盖字段时不触发守卫（写入面早退）。
	if _, err := requestOverrideNormalize(Credentials{
		"supported_endpoint_modes": []any{"interactions_json"},
	}, gemini); err != nil {
		t.Fatalf("无覆盖字段不应触发守卫：%v", err)
	}
}

func TestCreateRequestOverridesFamilyDomainWiring(t *testing.T) {
	store, scope := newCatalogWiringStore(t, "owner-override-family-create", nil)
	// priority 覆盖保存成功；覆盖值域不发起目录读取（写入面只做形状 + 协议族
	// 值域），支持模型目录断言已切 models 身份解析（夹具种子命中）。
	result, err := store.Create(context.Background(), catalogWiringCreateInput("family-hit",
		Credentials{"api_key": "sk-live-secret-1234567890", "service_tier_override": "priority"}, []string{"gpt-4o-mini"}, nil), scope)
	if err != nil {
		t.Fatal(err)
	}
	if result.ID == "" {
		t.Fatalf("create with overrides must succeed: id=%q", result.ID)
	}
	// default 哨兵 + 目录未声明任何档位的思考级别：无任何档位声明也恒可保存
	//（原「所选支持模型中没有模型支持/声明…」目录门禁语义反转，运行时降级/
	// 跳过）。
	if _, err := store.Create(context.Background(), catalogWiringCreateInput("family-bare",
		Credentials{"api_key": "sk-live-secret-1234567890", "service_tier_override": "default", "reasoning_effort_override": "xhigh"},
		[]string{"gpt-4o-mini"}, nil), scope); err != nil {
		t.Fatalf("default 与声明外档位应恒可保存：%v", err)
	}
	// 值域拒绝（族集之外）：turbo/ultra 仍被写入面拒绝。
	_, err = store.Create(context.Background(), catalogWiringCreateInput("family-tier-miss",
		Credentials{"api_key": "sk-live-secret-1234567890", "service_tier_override": "turbo"}, []string{"gpt-4o-mini"}, nil), scope)
	assertValidationError(t, err, "服务等级覆盖无效")
	_, err = store.Create(context.Background(), catalogWiringCreateInput("family-effort-miss",
		Credentials{"api_key": "sk-live-secret-1234567890", "reasoning_effort_override": "ultra"}, []string{"gpt-4o-mini"}, nil), scope)
	assertValidationError(t, err, "思考级别覆盖无效")
}

func TestPatchRequestOverridesFamilyDomainWiring(t *testing.T) {
	fake := &fakeAccountModelCatalog{catalog: []AccountModelCatalogFact{gptCatalogFact()}}
	store, scope := newCatalogWiringStore(t, "owner-override-family-patch", fake)
	created, err := store.Create(context.Background(), catalogWiringCreateInput("patch-family-target",
		Credentials{"api_key": "sk-live-secret-1234567890", "service_tier_override": "priority"}, []string{"gpt-4o-mini"}, nil), scope)
	if err != nil {
		t.Fatal(err)
	}
	// 支持模型换成目录内未声明任何档位的模型 → 通过（原目录门禁在该场景
	// 报「所选支持模型中没有模型支持服务等级 priority」，语义反转为放行）。
	// v27 §11.6 收缩路三：换集合移除检查模型锚点时必须显式提交新检查模型
	//（模型测试账户不允许悬空引用），与目录门禁无关；§2.1 三件套原子性要求
	// 三字段同时提交。
	newCheckModel := "gpt-4o"
	newCheckPreset := "gpt_openai_v1"
	newCheckMode := "chat_json"
	if _, err := store.Patch(context.Background(), created.ID, PatchInput{
		ExpectedConfigRevision:          1,
		SupportedModelItems:             testExactSupportItems("gpt-4o"),
		SupportedModelsPresent:          true,
		HealthCheckConnectionPresetCode: &newCheckPreset,
		HealthCheckEndpointMode:         &newCheckMode,
		HealthCheckModel:                &newCheckModel,
	}, scope); err != nil {
		t.Fatalf("目录未声明档位不得拦截既有覆盖：%v", err)
	}
	// 凭据参与时写入面族集校验仍生效：ultra → 400，事务回滚。
	_, err = store.Patch(context.Background(), created.ID, PatchInput{
		ExpectedConfigRevision: 2,
		CredentialsPatch:       true,
		CredentialsPresent:     true,
		Credentials:            Credentials{"reasoning_effort_override": "ultra"},
	}, scope)
	assertValidationError(t, err, "思考级别覆盖无效")
	// 回滚后修订号不变，族集内的 xhigh 可保存。
	if _, err := store.Patch(context.Background(), created.ID, PatchInput{
		ExpectedConfigRevision: 2,
		CredentialsPatch:       true,
		CredentialsPresent:     true,
		Credentials:            Credentials{"reasoning_effort_override": "xhigh"},
	}, scope); err != nil {
		t.Fatalf("族集内档位应可保存：%v", err)
	}
}

func TestBatchUpdateRequestOverridesFamilyDomainWiring(t *testing.T) {
	// 目录只声明 low/high 档：xhigh 不在任何目录声明中，族集校验放行（原
	// 「目录不支持 xhigh → 整批失败」语义反转为成功）。
	fake := &fakeAccountModelCatalog{catalog: []AccountModelCatalogFact{gptCatalogFact()}}
	store, scope := newCatalogWiringStore(t, "owner-override-family-batch", fake)
	first, err := store.Create(context.Background(), catalogWiringCreateInput("batch-family-a",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{"gpt-4o-mini"}, nil), scope)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Create(context.Background(), catalogWiringCreateInput("batch-family-b",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{"gpt-4o-mini"}, nil), scope)
	if err != nil {
		t.Fatal(err)
	}
	targets := []BatchUpdateTarget{
		{AccountID: first.ID, ConfigRevision: 1},
		{AccountID: second.ID, ConfigRevision: 1},
	}
	input := BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"reasoningEffortOverride": {Enabled: true, Value: "xhigh"},
		},
	}
	if _, err := store.BatchUpdate(context.Background(), input, scope); err != nil {
		t.Fatalf("族集内档位批量应成功（目录不再门禁）：%v", err)
	}
	// 上一次批量已提交，两个账户的修订号各递增一次；后续用例改用新修订号，
	// 否则失败会停在版本冲突而不是待验证的值域拒绝。失败批次整批回滚，
	// 修订号不再变化，两个值域臂可共用同一组修订号。
	targets = []BatchUpdateTarget{
		{AccountID: first.ID, ConfigRevision: 2},
		{AccountID: second.ID, ConfigRevision: 2},
	}
	// ultra/turbo 不在 openai 族全集 → 写入面归一化在批量事务内拒绝，整批
	// 回滚（all-or-nothing）。
	_, err = store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"reasoningEffortOverride": {Enabled: true, Value: "ultra"},
		},
	}, scope)
	assertValidationError(t, err, "思考级别覆盖无效")
	_, err = store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"serviceTierOverride": {Enabled: true, Value: "turbo"},
		},
	}, scope)
	assertValidationError(t, err, "服务等级覆盖无效")
}

// ---- modelMappings 目录校验 ----

func mapping(sourceModel, sourceFamily, upstreamModel, upstreamFamily string) ModelMapping {
	return ModelMapping{SourceModel: sourceModel, SourceEndpointFamily: sourceFamily, UpstreamModel: upstreamModel, UpstreamEndpointFamily: upstreamFamily}
}

func newCatalogWiringStore(t *testing.T, ownerID string, _ *fakeAccountModelCatalog) (*Store, AccessScope) {
	t.Helper()
	env := newTestEnv(t)
	// B4 W2：supportedModels 走 models 身份键解析（种子见 seedFixtureModels）；
	// B4 ⑥：目录读端口已退役，断言只读 models 单表，fake 参数保留仅为历史
	// 用例签名兼容。
	env.seedProviderAndDefaultGroup(t, ownerID)
	return env.store, AccessScope{ViewerID: ownerID, IsAdmin: true}
}

func catalogWiringCreateInput(name string, credentials Credentials, supportedModels []string, mappings []ModelMapping) CreateInput {
	merged := Credentials{"api_key": "sk-live-secret-1234567890", "base_url": "https://api.openai.com/v1"}
	for key, value := range credentials {
		merged[key] = value
	}
	// B1 断点批（设计 §8）：连接集合与健康检查三件套显式提交（检查模型取支持
	// 模型首个，缺失时回退 gpt-4o-mini——健康检查模型归属校验在目录断言之后
	// 的写链执行，不影响目录臂的断言次序）。
	healthModel := "gpt-4o-mini"
	if len(supportedModels) > 0 {
		healthModel = supportedModels[0]
	}
	healthMode := "chat_json"
	healthPreset := "gpt_openai_v1"
	return CreateInput{
		ProviderCode:        "gpt",
		Name:                name,
		AccountType:         "api_key",
		Credentials:         merged,
		SupportedModelItems: testExactSupportItems(supportedModels...),
		ModelMappings:       mappings,
		Status:              CreationStatus{Status: "active", SkipInitialHealthCheck: true, Schedulable: true},
		Connections: []ConnectionInput{{
			ConnectionPresetCode: healthPreset,
			BaseURL:              "https://api.openai.com/v1",
			EndpointModes:        []string{"chat_json", "chat_sse"},
			Enabled:              true,
		}},
		HealthCheckConnectionPresetCode: &healthPreset,
		HealthCheckEndpointMode:         &healthMode,
		HealthCheckModel:                &healthModel,
	}
}

// TestCreateWiresGptRequestOverridesAssertion 已随 2026-10-18 简化定案删除：
// 覆盖字段的写入面族集挂接见 TestCreateRequestOverridesFamilyDomainWiring，
// 支持模型目录断言挂接见 TestCreateWiresSupportedModelsCatalogAssertion。

func TestCreateWiresModelMappingCatalogAssertion(t *testing.T) {
	fake := &fakeAccountModelCatalog{catalog: []AccountModelCatalogFact{gptCatalogFact()}}
	store, scope := newCatalogWiringStore(t, "owner-catalog-mapping", fake)
	// v27 §6.2：messages→messages 属 10 pair 同族改名对，门禁是目标连接
	// mode（目录不是门禁，设计 §1「目录是字典，不是门禁」）；本夹具连接只启
	// 用 chat_json/chat_sse → 400 可归因文案（旧「供应商协议不支持」按供应商
	// 白名单的门禁随 v27 退役）。
	_, err := store.Create(context.Background(), catalogWiringCreateInput("mapping-gate",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{"gpt-4o-mini"},
		[]ModelMapping{mapping("gpt-4o-mini", "messages", "gpt-4o-mini", "messages")}), scope)
	assertValidationError(t, err, "账号模型别名目标协议 Messages 没有可执行的上游形态：目标连接未启用 messages_json/messages_sse 中任何形态，请先在连接 endpointModes 中启用")
	// 跨协议 chat_completions → responses 需要 native Responses 上游，openai
	// 档案白名单无该配对 → 400（统一可归因文案，2026-11-07 退役后无混合供应商引导）。
	_, err = store.Create(context.Background(), catalogWiringCreateInput("mapping-capability",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{"gpt-4o-mini"},
		[]ModelMapping{mapping("gpt-4o-mini", "chat_completions", "gpt-4o-mini", "responses")}), scope)
	assertValidationError(t, err, "账号模型别名协议矩阵外组合 Chat Completions 到 Responses：客户端协议与上游协议必须一致，不支持跨协议模型映射")
	// 已退役的 responses → chat_completions bridge 组合同样按矩阵外拒绝。
	_, err = store.Create(context.Background(), catalogWiringCreateInput("mapping-retired",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{"gpt-4o-mini"},
		[]ModelMapping{mapping("gpt-4o-mini", "responses", "gpt-4o-mini", "chat_completions")}), scope)
	assertValidationError(t, err, "账号模型别名协议矩阵外组合 Responses 到 Chat Completions：客户端协议与上游协议必须一致，不支持跨协议模型映射")
	// 同协议映射 + chat 端点能力：矩阵门通过后，写入侧按 v27 落
	// account_entry_mappings；映射源不得与支持项同名/恒等（§6.2 遮蔽与恒等
	// 拒绝），源改用别名。BUG-0337 起：载荷不带 targetConnectionPresetCode
	// 时，空 preset 回退到账户唯一启用连接（本 fixture 即创建链写入的健康
	// 检查连接 gpt_openai_v1）——映射成功落库；零连接/多连接的拒绝臂见
	// bug0337 回归测试。
	created, err := store.Create(context.Background(), catalogWiringCreateInput("mapping-hit",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{"gpt-4o-mini"},
		[]ModelMapping{mapping("mapping-hit-alias", "chat_completions", "gpt-4o-mini", "chat_completions")}), scope)
	if err != nil {
		t.Fatalf("唯一启用连接下空 preset 映射应回退落库: %v", err)
	}
	if hit := store.table("account_entry_mappings"); true {
		var count int
		if err := store.db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM "+hit+
			" WHERE account_id = $1 AND target_connection_id IN (SELECT id FROM "+store.table("account_connections")+" WHERE account_id = $2 AND connection_preset_code = 'gpt_openai_v1')", created.ID, created.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("映射应落库且 target_connection_id 回退命中唯一启用连接: %d", count)
		}
	}
}

// TestPatchWiresGptRequestOverridesAssertion / TestBatchUpdateWires
// GptRequestOverridesAssertion 已随 2026-10-18 简化定案删除（覆盖字段不再有
// 目录断言，族集挂接见 TestPatchRequestOverridesFamilyDomainWiring /
// TestBatchUpdateRequestOverridesFamilyDomainWiring）。patch 链「支持模型
// 目录外拒绝」的独立臂保留如下。

func TestPatchWiresSupportedModelsCatalogAssertion(t *testing.T) {
	fake := &fakeAccountModelCatalog{catalog: []AccountModelCatalogFact{gptCatalogFact()}}
	store, scope := newCatalogWiringStore(t, "owner-catalog-patch", fake)
	created, err := store.Create(context.Background(), catalogWiringCreateInput("patch-target",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{"gpt-4o-mini"}, nil), scope)
	if err != nil {
		t.Fatal(err)
	}
	// supportedModels 无序相等重提交不触发目录校验（config_revision 不递增）。
	if _, err := store.Patch(context.Background(), created.ID, PatchInput{
		ExpectedConfigRevision: 1,
		SupportedModelItems:    testExactSupportItems("gpt-4o-mini", "gpt-4o-mini"),
		SupportedModelsPresent: true,
	}, scope); err != nil {
		t.Fatal(err)
	}
	// v27 §1「目录是字典，不是门禁」：patch 链不再做支持模型目录校验，目录
	// 外名字可保存（原「目录外拒绝」臂随 v27 退役）。集合保留原检查模型锚点
	// gpt-4o-mini，避免触发与目录无关的 §11.6 收缩规则。
	_, err = store.Patch(context.Background(), created.ID, PatchInput{
		ExpectedConfigRevision: 1,
		SupportedModelItems:    testExactSupportItems("gpt-4o-mini", "gpt-o1"),
		SupportedModelsPresent: true,
	}, scope)
	if err != nil {
		t.Fatalf("目录外支持模型在 v27 不再门禁，应可保存：%v", err)
	}
}

// v27（自定义模型与模型映射设计 §1/§2）退役说明：原「未定价支持模型/映射
// 目标拒绝」用例（BUG-0344 判据）随「目录是字典，不是门禁；价格分级参考，
// 未定价不阻断」契约删除——绑定不再要求目录存在/active/有价，未定价由
// pricing_status=unpriced 表达，不复用写侧门禁。
func TestCreateWiresSupportedModelsCatalogAssertion(t *testing.T) {
	// 本测试后半段需要直写 providers/groups 种子（generic 语义供应商臂），
	// 直接持有 env 而不是 newCatalogWiringStore 包装。
	env := newTestEnv(t)
	env.seedProviderAndDefaultGroup(t, "owner-supported-create")
	store := env.store
	scope := AccessScope{ViewerID: "owner-supported-create", IsAdmin: true}
	// models 种子内 → 创建成功（vendor gpt + upstream_model + owner 可见 +
	// active，models 身份口径）。
	created, err := store.Create(context.Background(), catalogWiringCreateInput("supported-hit",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{"gpt-4o-mini"}, nil), scope)
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == "" {
		t.Fatal("created id must not be empty")
	}
	// v27 §1「目录是字典，不是门禁」：目录外名字（gpt-o1/gpt-o2）不再拒绝，
	// 创建放行（原「目录外 400 + 前 5 样本文案」臂随 v27 退役，改钉放行）。
	if _, err := store.Create(context.Background(), catalogWiringCreateInput("supported-miss",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{"gpt-o1", "gpt-o2"}, nil), scope); err != nil {
		t.Fatalf("目录外支持模型在 v27 不再门禁，应可创建：%v", err)
	}
	// 已退役的 openai 供应商（原 generic_http 账户形态）不得再创建：写侧按
	// 不支持的供应商显式拒绝，不回落通用连接器或空 vendor 账户（供应商退役
	// 与目录门禁无关，继续生效）。
	retiredInput := catalogWiringCreateInput("supported-retired-openai",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{"gpt-4o-mini"}, nil)
	retiredInput.ProviderCode = "openai"
	b1SetGenericConnections(&retiredInput, "https://api.openai.com/v1")
	_, err = store.Create(context.Background(), retiredInput, scope)
	assertValidationError(t, err, "不支持的供应商：openai")
}

// b1SetGenericConnections 把 §8 连接集合与健康检查三件套改写为
// gpt_openai_v1 形态（catalog wiring 测试臂使用；B1 断点批）。检查模型取
// 载荷支持模型首个（缺失时回退 gpt-4o-mini，两模型均在夹具 models 种子内）。
func b1SetGenericConnections(input *CreateInput, baseURL string) {
	preset := "gpt_openai_v1"
	mode := "chat_json"
	model := "gpt-4o-mini"
	if len(input.SupportedModelItems) > 0 {
		model = input.SupportedModelItems[0].Model
	}
	input.Connections = []ConnectionInput{{
		ConnectionPresetCode: preset,
		BaseURL:              baseURL,
		EndpointModes:        []string{"chat_json", "chat_sse"},
		Enabled:              true,
	}}
	input.HealthCheckConnectionPresetCode = &preset
	input.HealthCheckEndpointMode = &mode
	input.HealthCheckModel = &model
}

// TestBatchUpdateWiresSupportedModelsCatalogAssertion 改钉 v27 批量语义
// （目录不是门禁 §3；校验收敛 buildSupportModelSet / 写侧事务内路径）：
// 重复项归一化后集合相同 → 不变更；集合变化只做语法/exact 锚点校验，目录外
// 名字放行；空集合被 AssertSupportedModelsRequired 拒绝。
func TestBatchUpdateWiresSupportedModelsCatalogAssertion(t *testing.T) {
	fake := &fakeAccountModelCatalog{catalog: []AccountModelCatalogFact{gptCatalogFact()}}
	store, scope := newCatalogWiringStore(t, "owner-supported-batch", fake)
	first, err := store.Create(context.Background(), catalogWiringCreateInput("batch-supported-a",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{"gpt-4o-mini"}, nil), scope)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Create(context.Background(), catalogWiringCreateInput("batch-supported-b",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{"gpt-4o-mini"}, nil), scope)
	if err != nil {
		t.Fatal(err)
	}
	targets := []BatchUpdateTarget{
		{AccountID: first.ID, ConfigRevision: 1},
		{AccountID: second.ID, ConfigRevision: 1},
	}
	// 支持模型未变化（重复项/空白归一化后相同集合）→ 不变更（revision 不递增）。
	// supportedModels 批量 wire 为 v2 对象数组（73b1cb8b1 §11.5，字符串数组已退役）。
	if _, err := store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"supportedModels": {Enabled: true, Value: []any{
				map[string]any{"model": " gpt-4o-mini ", "matchMode": "exact"},
				map[string]any{"model": "gpt-4o-mini", "matchMode": "exact"},
			}},
		},
	}, scope); err != nil {
		t.Fatal(err)
	}
	// 目录外名字在 v27 不再门禁 → 批量成功（变更批递增 revision）。revision
	// 按当前落库值取（不变更批不推进 revision，配置版本以库为准）。集合保留
	// 现检查模型 gpt-4o-mini 作 exact 锚点（批量显式改集合时检查模型仍按
	// 「必须属于最终集合」严格校验，出集即 400——§11.5 语义）。
	p2b2CurrentRevision := func(t *testing.T, accountID string) int64 {
		t.Helper()
		var revision int64
		if err := store.db.QueryRowContext(context.Background(),
			store.bind(`SELECT config_revision FROM `+store.table("accounts")+` WHERE id = ?`), accountID).Scan(&revision); err != nil {
			t.Fatal(err)
		}
		return revision
	}
	targets = []BatchUpdateTarget{
		{AccountID: first.ID, ConfigRevision: p2b2CurrentRevision(t, first.ID)},
		{AccountID: second.ID, ConfigRevision: p2b2CurrentRevision(t, second.ID)},
	}
	if _, err := store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"supportedModels": {Enabled: true, Value: []any{
				map[string]any{"model": "gpt-o1", "matchMode": "exact"},
				map[string]any{"model": "gpt-4o-mini", "matchMode": "exact"},
			}},
		},
	}, scope); err != nil {
		t.Fatalf("目录外支持模型在 v27 批量不再门禁，应可保存：%v", err)
	}
	// 空集合：批量链 AssertSupportedModelsRequired 拒绝（事务回滚）。
	targets = []BatchUpdateTarget{
		{AccountID: first.ID, ConfigRevision: p2b2CurrentRevision(t, first.ID)},
		{AccountID: second.ID, ConfigRevision: p2b2CurrentRevision(t, second.ID)},
	}
	_, err = store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"supportedModels": {Enabled: true, Value: []any{}},
		},
	}, scope)
	// 空集合文案走批量链 supported_models.go 的 AssertSupportedModelsRequired
	// 端口拷贝（73b1cb8b1 重写；创建链 write.go 仍是 Base URL 旧拷贝）。
	assertValidationError(t, err, "账户支持模型不能为空，请至少提交一个该账户支持的上游模型")
}
func TestGenericNullVendorAccountWriteChecksModelsIdentityAndMappingGate(t *testing.T) {
	env := newTestEnv(t)
	// owner 默认分组（generic 供应商无 vendors 行，不需要 providers/profiles 种子）。
	ownerID := "owner-generic-nullvendor"
	now := time.Now().UTC().Format(time.RFC3339Nano)
	env.exec(t, `INSERT INTO groups (id, system_account_id, name, enabled, is_default, group_type, created_at, updated_at)
		VALUES ('grp-generic-default', ?, '通用默认分组', 1, 1, 'personal', ?, ?)`, ownerID, now, now)
	store := env.store
	scope := AccessScope{ViewerID: ownerID, IsAdmin: true}

	// §555 终态：legacy hybrid token 的能力域矩阵行已拆除（B4④），创建在能力
	// 域门按未注册上下文 400 拒绝。
	hybridInput := catalogWiringCreateInput("hybrid-rejected",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{"m1"}, nil)
	hybridInput.ProviderCode = "hybrid"
	b1SetGenericConnections(&hybridInput, "https://hybrid.example.com/v1")
	_, err := store.Create(context.Background(), hybridInput, scope)
	assertValidationError(t, err, "不支持的供应商：hybrid")

	// generic 账户 vendor_code=NULL：支持模型按 COALESCE(vendor,'') 身份键解析
	// （夹具 NULL vendor 行命中 m1）；providerProtocolProfileId 是过渡 DTO、
	// 创建链协议身份已由连接载荷推导（routes.go createBody 注释），不覆写。
	input := catalogWiringCreateInput("generic-nullvendor-hit",
		Credentials{"api_key": "sk-live-secret-1234567890", "supported_endpoint_modes": []any{"chat_json", "chat_sse"}},
		[]string{"m1"}, nil)
	input.ProviderCode = "gpt"
	b1SetGenericConnections(&input, "https://generic.example.com/v1")
	created, err := store.Create(context.Background(), input, scope)
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == "" {
		t.Fatal("generic create must succeed")
	}

	// 映射：per-profile 矩阵门 + target 模型 models 身份解析（写入侧双解析需要
	// 连接 + 支持成员前置事实，设计 §5.1/§9）。T52 门禁：映射 target 必须落
	// 在支持模型集合内，target 取创建集合内的 m1（NULL vendor 行）。
	env.seedAccountConnection(t, created.ID, "gpt_openai_v1", "outside-upstream")
	if _, err := store.Patch(context.Background(), created.ID, PatchInput{
		ExpectedConfigRevision: 1,
		ModelMappingsPresent:   true,
		ModelMappings: []ModelMapping{{
			SourceModel: "gpt-4o-mini", SourceEndpointFamily: "chat_completions",
			UpstreamModel: "m1", UpstreamEndpointFamily: "chat_completions",
		}},
	}, scope); err != nil {
		t.Fatal(err)
	}

	// 映射：target 不在支持模型集合 → patch 链 T52 预校验按 batch/import
	// 同文案 400 族拒绝（映射 target 锁进支持模型集合，设计 §5.1；越界 target
	// 在生产 PG 由复合外键 23503 兜底成 500，修复前无此语义化门禁）。上一
	// patch 递增 revision，期望值取成功返回的 config_revision。
	_, err = store.Patch(context.Background(), created.ID, PatchInput{
		ExpectedConfigRevision: 2,
		ModelMappingsPresent:   true,
		ModelMappings: []ModelMapping{{
			SourceModel: "gpt-4o-mini", SourceEndpointFamily: "chat_completions",
			TargetSupportedModel: "gpt-o1", TargetEndpointFamily: "chat_completions",
		}},
	}, scope)
	// v27 §6：映射目标必须落在最终支持项集合内（目录不是门禁）；T52 门文案
	// 为「不在本账户支持模型集合中」。源名与支持项 gpt-4o-mini 同名属遮蔽，
	// 但目标集合门在遮蔽门前先拒（校验次序以实际实现为准）。
	assertValidationError(t, err, "模型映射目标 gpt-o1 不在本账户支持模型集合中，请先在支持模型中声明该名字")
}

// TestPatchSupportedModelsUnorderedEqualityAndEmptyArray 对照归档
// normalizedSupportedModelsForPatch（account-management-patch.repository.ts:1513-1527）：
// 无序集合相等（unorderedStringListEquals）即视为未变化——同集合不同顺序的重
// 提交沿用当前集合，不触发目录校验；空数组在 Go patch 链由归一化入口的类型
// 守卫拒绝（anySliceOrNil 空集折叠，见断言处注释），create 链空数组保持归档
// assertAccountSupportedModelsRequired 文案。
func TestPatchSupportedModelsUnorderedEqualityAndEmptyArray(t *testing.T) {
	fake := &fakeAccountModelCatalog{catalog: []AccountModelCatalogFact{
		gptCatalogFact(),
		{Model: "aaa-model", SupportedAPIProtocols: []string{"chat_completions", "responses"},
			SupportedServiceTiers: []string{"priority"}, SupportedReasoningEfforts: []string{"low"}},
	}}
	store, scope := newCatalogWiringStore(t, "owner-supported-patch-order", fake)
	created, err := store.Create(context.Background(), catalogWiringCreateInput("patch-order-target",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{"gpt-4o-mini", "aaa-model"}, nil), scope)
	if err != nil {
		t.Fatal(err)
	}
	// create 链的目录断言读取次数即基线（gpt 无请求覆盖，仅支持模型断言读一次）。
	baseline := fake.callCount()
	// 同集合不同顺序的重提交：DB 行按 model ASC 排序（aaa-model, gpt-4o-mini），
	// 输入保持创建顺序（gpt-4o-mini, aaa-model）→ 无序相等 → 未变化，不触发
	// 目录校验（归档 unorderedStringListEquals 早退）。
	if _, err := store.Patch(context.Background(), created.ID, PatchInput{
		ExpectedConfigRevision: 1,
		SupportedModelItems:    testExactSupportItems("gpt-4o-mini", "aaa-model"),
		SupportedModelsPresent: true,
	}, scope); err != nil {
		t.Fatal(err)
	}
	if fake.callCount() != baseline {
		t.Fatalf("unordered-equal resubmission must skip the catalog assertion, calls %d -> %d", baseline, fake.callCount())
	}
	// 空数组：v27 §5.3 每个账户至少一个 exact 锚点、集合非空——patch 链空集
	// 在 buildSupportModelSet 拒绝（原「必须是字符串数组」是旧归一化入口文案，
	// 空 [] 现已作为显式空集合进入存储层校验）。
	_, err = store.Patch(context.Background(), created.ID, PatchInput{
		ExpectedConfigRevision: 1,
		SupportedModelItems:    testExactSupportItems(),
		SupportedModelsPresent: true,
	}, scope)
	assertValidationError(t, err, "账户支持模型不能为空，请至少提交一个该账户支持的上游模型")
	// create 链空数组同文案（§5.3 非空集合契约）。
	_, err = store.Create(context.Background(), catalogWiringCreateInput("supported-empty",
		Credentials{"api_key": "sk-live-secret-1234567890"}, []string{}, nil), scope)
	assertValidationError(t, err, "账户支持模型不能为空，请至少提交一个该账户支持的上游模型")
}

// TestAccountBindingAcceptsMediaPricingOnlyModel 钉住 AC-017：只有
// media_pricing_json、没有任何 legacy 价格列的自定义媒体模型可以被账户绑定；
// 非法模板按无价处理且不得回落到 legacy（AC-016）。
