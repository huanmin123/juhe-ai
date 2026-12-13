package accountstransfer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	capabilitydomain "github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
	"github.com/jackc/pgx/v5/pgconn"
	"strings"
)

// M09 import slice: the POST /accounts/import/preview + /accounts/import/confirm
// family ported from backend/src/modules/accounts/account-import.routes.ts and
// the account-import*.ts pipeline (root validation, proxy/group/account
// planning, duplicate marking and the resource/account creators). Preview
// returns the plan without touching the database; confirm executes the plan
// with the same create semantics as POST /accounts (Store.Create). The
// credential normalization service, client-compatibility/endpoint-mode
// compatibility asserts, the gpt request-override validation and the pending
// health-check worker dispatch stay with the companion slices (the credential
// record is sealed as provided, exactly like the M08 create path).

// ImportOptions mirrors AccountImportOptions; nil pointers take the Node
// defaults (all three enabled).
type ImportOptions struct {
	CreateMissingGroups  *bool `json:"createMissingGroups,omitempty"`
	CreateMissingProxies *bool `json:"createMissingProxies,omitempty"`
	SkipDuplicates       *bool `json:"skipDuplicates,omitempty"`
}

func (o ImportOptions) resolve() (groups, proxies, duplicates bool) {
	groups = o.CreateMissingGroups == nil || *o.CreateMissingGroups
	proxies = o.CreateMissingProxies == nil || *o.CreateMissingProxies
	duplicates = o.SkipDuplicates == nil || *o.SkipDuplicates
	return groups, proxies, duplicates
}

// ImportAccountsSummary mirrors the accounts block of AccountImportSummary.
type ImportAccountsSummary struct {
	Total  int `json:"total"`
	Create int `json:"create"`
	Skip   int `json:"skip"`
	Failed int `json:"failed"`
}

// ImportProxiesSummary mirrors the proxies block of AccountImportSummary.
type ImportProxiesSummary struct {
	Total  int `json:"total"`
	Create int `json:"create"`
	Reuse  int `json:"reuse"`
	Skip   int `json:"skip"`
	Failed int `json:"failed"`
}

// ImportGroupsSummary mirrors the groups block of AccountImportSummary.
type ImportGroupsSummary struct {
	Create int `json:"create"`
	Reuse  int `json:"reuse"`
	Failed int `json:"failed"`
}

// ImportSummary mirrors AccountImportSummary.
type ImportSummary struct {
	Accounts ImportAccountsSummary `json:"accounts"`
	Proxies  ImportProxiesSummary  `json:"proxies"`
	Groups   ImportGroupsSummary   `json:"groups"`
	// Families 是 v5 嵌套导入的父容器汇总；v4 文档省略，保持既有响应形状。
	Families *ImportFamiliesSummary `json:"families,omitempty"`
}

// ImportItem mirrors AccountImportItem.
type ImportItem struct {
	Index          int     `json:"index"`
	Ref            *string `json:"ref,omitempty"`
	Name           *string `json:"name,omitempty"`
	ProviderCode   *string `json:"providerCode,omitempty"`
	ProtocolFamily *string `json:"protocolFamily,omitempty"`
	// ProtocolFace 是包内账户协议回显（v4）：chat 行必填且必须属于解析出的
	// preset 声明面；五域行回显域名。
	ProtocolFace    *string `json:"protocolFace,omitempty"`
	ProtocolCode    *string `json:"protocolCode,omitempty"`
	ProtocolVersion *string `json:"protocolVersion,omitempty"`
	// CapabilityDomain 是包内账户的推导域回显（M2 导入严格校验）：凭据声明
	// 经共享包 ParseEndpointModes + DeriveDomain 推导；声明缺失按 chat；声明
	// 缺失/空/null/非数组/含未知值等无法推导的形态不回显（由既有归一化错误
	// 报失败）。
	CapabilityDomain *string `json:"capabilityDomain,omitempty"`
	GroupName        *string `json:"groupName,omitempty"`
	GroupID          *string `json:"groupId,omitempty"`
	ProxyRef         *string `json:"proxyRef,omitempty"`
	// ProxyPoolRef 是代理池导入引用回显（代理池设计 §8.4 导入预览）。
	ProxyPoolRef *string  `json:"proxyPoolRef,omitempty"`
	Action       string   `json:"action"`
	Messages     []string `json:"messages"`
	Warnings     []string `json:"warnings"`
	AccountID    *string  `json:"accountId,omitempty"`
	// FamilyID 是 v5 子账户条目所属父容器（执行成功后回填）；独立账户为空。
	FamilyID *string `json:"familyId,omitempty"`
}

// ImportProxyItem mirrors AccountImportProxyItem.
type ImportProxyItem struct {
	Index          int      `json:"index"`
	Ref            *string  `json:"ref,omitempty"`
	Name           *string  `json:"name,omitempty"`
	Action         string   `json:"action"`
	Messages       []string `json:"messages"`
	Warnings       []string `json:"warnings"`
	ProxyProfileID *string  `json:"proxyProfileId,omitempty"`
}

// ImportResult mirrors AccountImportResult.
type ImportResult struct {
	Type      string              `json:"type"`
	Version   int                 `json:"version"`
	Mode      string              `json:"mode"`
	CanImport bool                `json:"canImport"`
	Imported  bool                `json:"imported"`
	Summary   ImportSummary       `json:"summary"`
	Accounts  []ImportItem        `json:"accounts"`
	Families  []ImportFamilyItem  `json:"families,omitempty"`
	Proxies   []ImportProxyItem   `json:"proxies"`
	Messages  []string            `json:"messages"`
	Source    ImportSourceSummary `json:"source"`
}

const (
	ImportActionCreate = "create"
	ImportActionReuse  = "reuse"
	ImportActionSkip   = "skip"
	ImportActionFailed = "failed"
)

// ---- request payload (accountImportRequestSchema.strict()) ----

type ImportRequest struct {
	Data       any
	SourceMode string
	Options    ImportOptions
}

func ParseImportBody(body map[string]any) (ImportRequest, bool) {
	for key := range body {
		switch key {
		case "data", "sourceMode", "options":
		default:
			return ImportRequest{}, false
		}
	}
	request := ImportRequest{}
	if value, exists := body["data"]; exists {
		request.Data = value
	}
	if value, exists := body["sourceMode"]; exists && value != nil {
		text, ok := value.(string)
		if !ok || !ImportSourceModes[text] {
			return ImportRequest{}, false
		}
		request.SourceMode = text
	}
	if value, exists := body["options"]; exists && value != nil {
		record, ok := value.(map[string]any)
		if !ok {
			return ImportRequest{}, false
		}
		for key := range record {
			switch key {
			case "createMissingGroups", "createMissingProxies", "skipDuplicates":
			default:
				return ImportRequest{}, false
			}
		}
		if raw, exists := record["createMissingGroups"]; exists && raw != nil {
			enabled, ok := raw.(bool)
			if !ok {
				return ImportRequest{}, false
			}
			request.Options.CreateMissingGroups = &enabled
		}
		if raw, exists := record["createMissingProxies"]; exists && raw != nil {
			enabled, ok := raw.(bool)
			if !ok {
				return ImportRequest{}, false
			}
			request.Options.CreateMissingProxies = &enabled
		}
		if raw, exists := record["skipDuplicates"]; exists && raw != nil {
			enabled, ok := raw.(bool)
			if !ok {
				return ImportRequest{}, false
			}
			request.Options.SkipDuplicates = &enabled
		}
	}
	return request, true
}

// ---- providers ----

type importProviderProfile struct {
	id              string
	providerCode    string
	name            string
	enabled         bool
	protocolCode    string
	protocolVersion string
	// preset 是该档案在 registry 中唯一对应的 connection preset（T254）。
	preset string
}

type ImportProvider struct {
	code    string
	enabled bool
}

// importProtocolForPreset 把 registry preset 的协议面投影为导入链需要的
// (protocol_code, protocol_version)。纯媒体 preset（surface 空）与媒体适配器
// 同口径落 openai 族；未知 surface fail closed。
func importProtocolForPreset(preset string) (string, string, bool) {
	surface, ok := contracts.PresetProtocolSurface(preset)
	if !ok {
		return "", "", false
	}
	switch surface {
	case contracts.SurfaceOpenAIV1, "":
		return accountscore.OpenAIProtocolCode, accountscore.OpenAIProtocolVersion, true
	case contracts.SurfaceAnthropicV1:
		return accountscore.AnthropicProtocolCode, accountscore.AnthropicProtocolVersion, true
	case contracts.SurfaceGeminiV1Beta:
		return accountscore.GeminiProtocolCode, accountscore.GeminiProtocolVersion, true
	default:
		return "", "", false
	}
}

// importProviderProfileFor 按 registry 的 preset↔profile 唯一映射合成导入
// 档案身份：档案必须已登记、属于该 vendor 的对话/媒体连接组合，协议码/版本
// 与账户类型允许集均由 registry 派生。未知或跨 vendor 档案返回 nil，由调用方
// 报「供应商未配置协议档案」；不得按 vendor 默认协议静默接受任意档案 ID。
func importProviderProfileFor(provider *ImportProvider, requestedProfileID string) *importProviderProfile {
	if provider == nil {
		return nil
	}
	requested := strings.TrimSpace(requestedProfileID)
	if requested == "" {
		return nil
	}
	preset, ok := contracts.PresetForProfileID(requested)
	if !ok {
		return nil
	}
	protocolCode, protocolVersion, ok := importProtocolForPreset(preset)
	if !ok {
		return nil
	}
	if !importPresetBelongsToVendor(provider.code, preset) {
		return nil
	}
	return &importProviderProfile{
		id: requested, providerCode: provider.code, name: requested,
		enabled:      provider.enabled,
		protocolCode: protocolCode, protocolVersion: protocolVersion,
		preset: preset,
	}
}

// importPresetBelongsToVendor 判定 preset 是否在 vendor 的连接组合中登记
// （导入档案兼容路径的归属校验）。
func importPresetBelongsToVendor(vendorCode, preset string) bool {
	for _, combo := range contracts.AllowedConnectorCombos() {
		if combo.Vendor == vendorCode && combo.Preset == preset {
			return true
		}
	}
	return false
}

func (s *Service) LoadImportProviders(ctx context.Context) (map[string]*ImportProvider, error) {
	providers := map[string]*ImportProvider{}
	// 目标 schema（§9.1/§9.3）：vendors 单表；旧 providers /
	// provider_protocol_profiles 不再存在，档案身份由 registry 派生。
	rows, err := s.store.DB().QueryContext(ctx, s.store.Bind(`SELECT code, enabled
		FROM `+s.store.Table("vendors")))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var code string
		var enabled int64
		if err := rows.Scan(&code, &enabled); err != nil {
			return nil, err
		}
		// vendors.default_supported_models_json 已随 revision 37 删列（P2b2
		// registry 默认名收编）：支持模型缺省统一由 contracts registry 的
		// vendor × domain 默认 exact 具体名承载（validateImportModelCatalog
		// Fields 消费），vendor 行不再携带清单。
		provider := &ImportProvider{code: code, enabled: enabled == 1}
		providers[code] = provider
	}
	// 目标 schema（§9.1/§9.3）只注册 registry 厂商（十家真实厂商 + generic）：
	// 不再合成 "openai" 兼容条目。非原生来源由适配器按模型名推断厂商后写入
	// 真实 providerCode；原生导入文档携带 openai/hybrid 词根时按「不支持的供应商」
	// 拒绝，不静默落通用连接器。
	return providers, rows.Err()
}

// ---- plan model ----

// ImportGroupCreatePlan mirrors the planned group creation (facade test
// literals consume the exported fields).
type ImportGroupCreatePlan struct {
	Name string
}

type normalizedImportProxy struct {
	index       int
	ref         string
	name        string
	proxyType   string
	host        string
	port        int
	username    string
	password    string
	description string
	enabled     bool
}

type importProxyPlan struct {
	source         normalizedImportProxy
	item           ImportProxyItem
	proxyProfileID string
}

// NormalizedImportAccount mirrors the normalized import account row (facade
// test literals consume the exported message plumbing).
type NormalizedImportAccount struct {
	index          int
	ref            string
	name           string
	providerCode   string
	protocolFamily string
	// protocolFace 是 v4 账户行协议（chat 行必填，五域行由域名回填）。
	protocolFace string
	// protocols / testProtocol 是 2026-12-02 去供应商化批的加法字段（v4 兼容）：
	// 通用中转账户可导入多协议集合；缺省仍按单 protocolFace 行为。
	protocols       []string
	testProtocol    string
	protocolCode    string
	protocolVersion string
	status          string
	// connectionPreset 是账户唯一连接解析出的 registry preset；由
	// protocolFamily + capabilityDomain 唯一派生（v1/v2 旧包可按
	// providerProtocolProfileId 或 connections[0].connectionPresetCode 回落）。
	connectionPreset string
	// baseURL 是账户唯一连接的上游版本根（v3 baseUrl；旧包取
	// connections[0].baseUrl 或凭据 base_url）。
	baseURL        string
	credentials    accountscore.Credentials
	groupID        string
	groupName      string
	proxyRef       string
	proxyProfileID string
	// proxyPoolRef / proxyPoolID 是代理池导入引用（代理池设计 §8.4）：与
	// proxyRef/proxyProfileId 互斥；proxyPoolRef 是导出侧 "proxy-pool-<id>"
	// 引用。解析后的池 ID 落 plan.proxyPoolID，经 Store.Create 分配租约。
	proxyPoolRef     string
	proxyPoolID      string
	concurrencyLimit int
	// rpmLimit 是导入包的每分钟请求上限（AI账户每分钟请求上限设计 §6.4）：非负
	// 整数，0 合法（不限制），-1 哨兵 = 键缺失（落列 0）。
	rpmLimit             int
	priority             int
	superPriorityEnabled *bool
	fallbackEnabled      *bool
	supportedModels      []string
	// supportedModelItems 是 v2 对象载荷的支持项（名字 + matchMode）；v1 与
	// 适配器合成的字符串载荷逐项 exact。supportedModels 保持名字投影，供
	// 消息文案与适配器分支消费。
	supportedModelItems     []accountscore.SupportedModelInput
	healthCheckModel        string
	modelMappings           []accountscore.ModelMapping
	tags                    []string
	accountExpiresAt        string
	availabilityScheduleRaw any
	notes                   string
	// capabilityDomain 是包内账户的推导域（M2 导入严格校验）：随创建负载
	// 写入 accounts.capability_domain，执行链经 Store.Create 重验 ⊆ allowed。
	capabilityDomain string

	// backgroundProbeEnabled 是导入包的后台自动探测总开关（总开关设计 §8）：
	// nil = 未提交（缺省开启，行为零变化）；显式关闭落手动模式导入语义。
	backgroundProbeEnabled *bool
	// temporaryUnavailableContinuousProbeEnabled 是父层共享配置的持续探活
	// 开关（v5 族导入）；独立账户导入仍按既有列默认值处理。
	temporaryUnavailableContinuousProbeEnabled *bool

	// Messages aliases the plan item's message list (Node aliases
	// item.messages into the normalized source).
	Messages *[]string
}

// Push appends one plan message (a nil message list stays a no-op).
func (a *NormalizedImportAccount) Push(message string) {
	if a.Messages == nil {
		return
	}
	*a.Messages = append(*a.Messages, message)
}

type importAccountPlan struct {
	source         NormalizedImportAccount
	item           ImportItem
	groupID        string
	proxyProfileID string
	// proxyPoolID 是解析后的已存在池 ID（§8.4）：执行链经 Store.Create 分配
	// 租约（reason=initial）；缺失/停用池时账户条目失败，不静默丢绑。
	proxyPoolID string
}

// ImportPlan mirrors the full import plan (facade test literals consume the
// exported options field).
type ImportPlan struct {
	result             *ImportResult
	accounts           []importAccountPlan
	families           []importFamilyPlan
	proxies            []importProxyPlan
	groupIDsByKey      map[string]string
	groupNamesToCreate map[string]ImportGroupCreatePlan
	Options            ImportOptions
}

// importPlanContext carries the shared lookup state (providers, options,
// access) across the planning stages.
type importPlanContext struct {
	store       *Service
	access      accountscore.AccessScope
	targetOwner string
	providers   map[string]*ImportProvider
	options     ImportOptions
	// sourceMode 是本次导入的来源模式（B1 断点批：非原生来源的适配器合成
	// 记录按适配器契约补齐健康检查模型维度）。
	sourceMode string

	// documentVersion 是导入文档协议版本（§11.5）：1 = 字符串支持项与遗留
	// 映射键；2 = {model, matchMode} 对象与 v27 映射键 + 缺省回填语义。
	documentVersion int

	groupLookup map[string]*importGroupOption
	proxyLookup map[string]*ImportProxyOption
}

func (c *importPlanContext) createMissingGroups() bool {
	enabled, _, _ := c.options.resolve()
	return enabled
}

func (c *importPlanContext) createMissingProxies() bool {
	_, enabled, _ := c.options.resolve()
	return enabled
}

func (c *importPlanContext) skipDuplicates() bool {
	_, _, enabled := c.options.resolve()
	return enabled
}

type importGroupOption struct {
	id   string
	name string
}

type ImportProxyOption struct {
	id      string
	name    string
	enabled bool
}

func importTargetOwner(access accountscore.AccessScope) (string, error) {
	// importTargetSystemAccountId: manageableSystemAccountId ?? the caller id.
	owner := access.ManageableID()
	if owner == "" {
		owner = access.ViewerID
	}
	if strings.TrimSpace(owner) == "" {
		return "", &accountscore.ValidationError{Message: "缺少系统账户上下文"}
	}
	return owner, nil
}

// PreviewImport mirrors previewAccountImportAsync: the adapted source document
// is validated and planned without any write.
func (s *Service) PreviewImport(ctx context.Context, data any, sourceMode string, options ImportOptions, access accountscore.AccessScope) (*ImportResult, error) {
	ctx = accountscore.EnsureCtx(ctx)
	plan, err := s.buildImportPlan(ctx, data, sourceMode, options, access)
	if err != nil {
		return nil, err
	}
	return plan.result, nil
}

// ExecuteImport mirrors executeAccountImportAsync: plan, then execute the
// resource/account creators. Per-item failures are rendered into the result;
// store-level failures surface as errors (the route maps them to 400).
func (s *Service) ExecuteImport(ctx context.Context, data any, sourceMode string, options ImportOptions, access accountscore.AccessScope) (*ImportResult, error) {
	ctx = accountscore.EnsureCtx(ctx)
	plan, err := s.buildImportPlan(ctx, data, sourceMode, options, access)
	if err != nil {
		return nil, err
	}
	result := plan.result
	result.Mode = "import"
	if !result.CanImport {
		return result, nil
	}
	if err := s.executeImportPlan(ctx, plan, access); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Service) buildImportPlan(ctx context.Context, data any, sourceMode string, rawOptions ImportOptions, access accountscore.AccessScope) (*ImportPlan, error) {
	if strings.TrimSpace(sourceMode) == "" {
		sourceMode = ImportSourceNative
	}
	if !ImportSourceModes[sourceMode] {
		return nil, &accountscore.ValidationError{Message: "账户导入参数无效"}
	}
	owner, err := importTargetOwner(access)
	if err != nil {
		return nil, err
	}
	providers, err := s.LoadImportProviders(ctx)
	if err != nil {
		return nil, err
	}

	result := &ImportResult{
		Type: AccountImportProtocolType, Version: AccountImportProtocolVersion, Mode: "preview",
		Accounts: []ImportItem{}, Proxies: []ImportProxyItem{}, Messages: []string{},
	}
	emptyPlan := &ImportPlan{
		result: result, groupIDsByKey: map[string]string{},
		groupNamesToCreate: map[string]ImportGroupCreatePlan{}, Options: rawOptions,
	}

	adaptedData, source := AdaptImportSource(data, sourceMode, s.deps.AssertSafeUpstreamBaseURL)
	result.Source = source

	validationMessages := []string{}
	rawAccounts, rawFamilies, rawProxies, documentVersion, ok := validateImportRoot(adaptedData, &validationMessages)
	if !ok {
		result.Messages = append(result.Messages, validationMessages...)
		return emptyPlan, nil
	}
	result.Version = documentVersion

	planCtx := &importPlanContext{
		store: s, access: access, targetOwner: owner, providers: providers,
		options: rawOptions, sourceMode: sourceMode, documentVersion: documentVersion,
	}
	proxyPlans, proxyByRef := s.planImportProxies(ctx, rawProxies, planCtx)

	groupIDsByKey := map[string]string{}
	groupNamesToCreate := map[string]ImportGroupCreatePlan{}
	accounts := make([]importAccountPlan, 0, len(rawAccounts))
	allPlans := make([]*importAccountPlan, 0, len(rawAccounts))
	nextAccountIndex := 1
	for _, raw := range rawAccounts {
		plan, err := s.planImportAccount(ctx, raw, nextAccountIndex, planCtx, proxyByRef, groupIDsByKey, groupNamesToCreate)
		if err != nil {
			return nil, err
		}
		nextAccountIndex++
		accounts = append(accounts, plan)
	}
	for index := range accounts {
		allPlans = append(allPlans, &accounts[index])
	}
	families := make([]importFamilyPlan, 0, len(rawFamilies))
	for index, raw := range rawFamilies {
		plan, err := s.planImportFamily(ctx, raw, index+1, planCtx, proxyByRef, groupIDsByKey, groupNamesToCreate, &nextAccountIndex)
		if err != nil {
			return nil, err
		}
		families = append(families, plan)
	}
	for familyIndex := range families {
		for memberIndex := range families[familyIndex].members {
			allPlans = append(allPlans, &families[familyIndex].members[memberIndex])
		}
	}
	markDuplicateImportItems(allPlans, planCtx.skipDuplicates())
	normalizeImportFamilyActions(families)

	result.Proxies = renderImportProxyItems(proxyPlans)
	result.Accounts = renderImportAccountItems(accounts)
	result.Families = renderImportFamilyItems(families)
	allItems := append([]ImportItem{}, result.Accounts...)
	for familyIndex := range result.Families {
		allItems = append(allItems, result.Families[familyIndex].Members...)
	}
	result.Summary = buildImportSummary(allItems, result.Proxies, groupNamesToCreate)
	familySummary := &ImportFamiliesSummary{Total: len(result.Families)}
	for familyIndex := range result.Families {
		switch result.Families[familyIndex].Action {
		case ImportActionCreate:
			familySummary.Create++
		case ImportActionSkip:
			familySummary.Skip++
		default:
			familySummary.Failed++
		}
	}
	if len(result.Families) > 0 {
		result.Summary.Families = familySummary
	} else {
		familySummary = &ImportFamiliesSummary{}
	}
	result.CanImport = result.Summary.Accounts.Failed == 0 &&
		result.Summary.Proxies.Failed == 0 &&
		familySummary.Failed == 0 &&
		result.Summary.Accounts.Create > 0

	return &ImportPlan{
		result: result, accounts: accounts, families: families, proxies: proxyPlans,
		groupIDsByKey: groupIDsByKey, groupNamesToCreate: groupNamesToCreate,
		Options: rawOptions,
	}, nil
}

// ---- root validation (account-import-root-validation.ts) ----

// importRootKeys 增加顶层 proxyPools（代理池设计 §8.4 导入协议）：第一版只读
// 引用，不创建池；目标环境缺失/停用池时按账户级失败明确拒绝（不静默丢绑、
// 不直连）。
var importRootKeys = map[string]bool{"type": true, "version": true, "proxies": true, "proxyPools": true, "accounts": true, "families": true}

// validateImportRoot 校验导入文档根形状并解析协议版本。v4 = 扁平 accounts；
// v5 = 扁平 accounts + 嵌套 families[].members[]（AI账户父子账户设计 §10.4）。
// 读取侧同时接受 v4 与 v5；v3 及更早明确拒绝。
func validateImportRoot(data any, messages *[]string) (rawAccounts, rawFamilies, rawProxies []any, documentVersion int, ok bool) {
	record, isRecord := data.(map[string]any)
	if !isRecord {
		*messages = append(*messages, "导入内容必须是 JSON 对象")
		return nil, nil, nil, 0, false
	}
	appendUnknownImportFields(record, importRootKeys, "导入内容", messages)
	if text, isText := record["type"].(string); !isText || text != AccountImportProtocolType {
		*messages = append(*messages, "type 必须是 "+AccountImportProtocolType)
	}
	version := 0
	if rawVersion, isNumber := record["version"].(float64); isNumber {
		candidate := int(rawVersion)
		if candidate == AccountImportProtocolVersion || candidate == AccountImportProtocolVersionFamily {
			version = candidate
		}
	}
	if version == 0 {
		*messages = append(*messages, fmt.Sprintf("version 必须是 %d 或 %d（v3 及更早导入包已不再支持：一个账户恰好一个协议，请重新导出或在每个账户行补齐 protocolFace）",
			AccountImportProtocolVersion, AccountImportProtocolVersionFamily))
	}
	if len(*messages) > 0 {
		return nil, nil, nil, 0, false
	}

	rawProxies, _ = record["proxies"].([]any)
	if _, exists := record["proxies"]; exists {
		if _, isArray := record["proxies"].([]any); !isArray {
			*messages = append(*messages, "proxies 必须是数组")
		}
	}
	// 顶层 proxyPools（代理池设计 §8.4）：第一版只读引用段，只校验数组形态
	//（条目在账户池引用解析时按已存在池消费，不创建、不据此建池）。
	if raw, exists := record["proxyPools"]; exists {
		if _, isArray := raw.([]any); !isArray {
			*messages = append(*messages, "proxyPools 必须是数组")
		}
	}
	rawAccounts, _ = record["accounts"].([]any)
	if _, exists := record["accounts"]; exists {
		if _, isArray := record["accounts"].([]any); !isArray {
			*messages = append(*messages, "accounts 必须是数组")
		}
	}
	rawFamilies, _ = record["families"].([]any)
	if _, exists := record["families"]; exists {
		if version < AccountImportProtocolVersionFamily {
			*messages = append(*messages, fmt.Sprintf("families 仅支持 version %d 导入包", AccountImportProtocolVersionFamily))
		} else if _, isArray := record["families"].([]any); !isArray {
			*messages = append(*messages, "families 必须是数组")
		}
	}
	if len(*messages) > 0 {
		return nil, nil, nil, 0, false
	}
	if version < AccountImportProtocolVersionFamily && len(rawFamilies) > 0 {
		*messages = append(*messages, fmt.Sprintf("families 仅支持 version %d 导入包", AccountImportProtocolVersionFamily))
		return nil, nil, nil, 0, false
	}
	totalAccounts := len(rawAccounts)
	for _, rawFamily := range rawFamilies {
		family, isObject := rawFamily.(map[string]any)
		if !isObject {
			continue
		}
		if members, isArray := family["members"].([]any); isArray {
			totalAccounts += len(members)
		}
	}
	if totalAccounts == 0 {
		*messages = append(*messages, "accounts 或 families 至少需要 1 条账户")
		return nil, nil, nil, 0, false
	}
	if totalAccounts > MaxImportedAccounts {
		*messages = append(*messages, fmt.Sprintf("单次最多导入 %d 条账户（父子账户的成员计入）", MaxImportedAccounts))
		return nil, nil, nil, 0, false
	}
	if len(rawFamilies) > MaxImportedAccounts {
		*messages = append(*messages, fmt.Sprintf("families 单次最多导入 %d 个父容器", MaxImportedAccounts))
		return nil, nil, nil, 0, false
	}
	if len(rawProxies) > MaxImportedProxies {
		*messages = append(*messages, fmt.Sprintf("proxies 单次最多导入 %d 条", MaxImportedProxies))
		return nil, nil, nil, 0, false
	}
	return rawAccounts, rawFamilies, rawProxies, version, true
}

func appendUnknownImportFields(record map[string]any, allowed map[string]bool, label string, messages *[]string) {
	unknown := []string{}
	for key := range record {
		if !allowed[key] {
			unknown = append(unknown, key)
		}
	}
	accountscore.SortStrings(unknown)
	if len(unknown) > 0 {
		*messages = append(*messages, label+"包含未知字段："+strings.Join(unknown, "、"))
	}
}

// ---- field parser (account-import-field-parser.ts) ----

func ImportOptionalTextField(record map[string]any, key, label string, messages *[]string) string {
	value, exists := record[key]
	if !exists {
		return ""
	}
	text, ok := value.(string)
	if !ok {
		*messages = append(*messages, label+"必须是字符串")
		return ""
	}
	return strings.TrimSpace(text)
}

func ImportOptionalBooleanField(record map[string]any, key, label string, messages *[]string) *bool {
	value, exists := record[key]
	if !exists {
		return nil
	}
	enabled, ok := value.(bool)
	if !ok {
		*messages = append(*messages, label+"必须是布尔值")
		return nil
	}
	return &enabled
}

func ImportOptionalPositiveIntegerField(record map[string]any, key, label string, messages *[]string) int {
	value, exists := record[key]
	if !exists {
		return 0
	}
	number, ok := value.(float64)
	if !ok || number != float64(int64(number)) {
		*messages = append(*messages, label+"必须是整数")
		return 0
	}
	if number > float64(accountscore.MaxInt4) {
		*messages = append(*messages, label+"不能超过 2147483647")
		return 0
	}
	if int(number) <= 0 {
		*messages = append(*messages, label+"必须是大于 0 的整数")
		return 0
	}
	return int(number)
}

func ImportOptionalNonNegativeIntegerField(record map[string]any, key, label string, messages *[]string) int {
	value, exists := record[key]
	if !exists {
		return -1
	}
	number, ok := value.(float64)
	if !ok || number != float64(int64(number)) {
		*messages = append(*messages, label+"必须是整数")
		return -1
	}
	if number < 0 {
		*messages = append(*messages, label+"必须是大于等于 0 的整数")
		return -1
	}
	if number > float64(accountscore.MaxInt4) {
		*messages = append(*messages, label+"不能超过 2147483647")
		return -1
	}
	return int(number)
}

func ImportOptionalStringArrayField(record map[string]any, key, label string, messages *[]string) []string {
	value, exists := record[key]
	if !exists {
		return nil
	}
	list, ok := value.([]any)
	if !ok || len(list) == 0 {
		*messages = append(*messages, label+"必须是非空字符串数组")
		return nil
	}
	items := []string{}
	for _, item := range list {
		text, ok := item.(string)
		if !ok || strings.TrimSpace(text) == "" {
			*messages = append(*messages, label+"必须是非空字符串数组")
			return nil
		}
		items = append(items, strings.TrimSpace(text))
	}
	return items
}

// ImportOptionalSupportModelItemsField 解析 v2 supportedModels（自定义模型与
// 模型映射设计 §11.5 + AI账户导入协议）：{model, matchMode} 对象数组，
// matchMode 省略默认 exact；v2 不再接受裸字符串条目（v1 字符串文件走
// ImportOptionalStringArrayField）。
func ImportOptionalSupportModelItemsField(record map[string]any, key, label string, messages *[]string) []accountscore.SupportedModelInput {
	value, exists := record[key]
	if !exists {
		return nil
	}
	list, ok := value.([]any)
	if !ok || len(list) == 0 {
		*messages = append(*messages, label+"必须是非空 { model, matchMode } 对象数组")
		return nil
	}
	items := []accountscore.SupportedModelInput{}
	for _, entry := range list {
		object, isObject := entry.(map[string]any)
		if !isObject {
			*messages = append(*messages, label+"必须是非空 { model, matchMode } 对象数组")
			return nil
		}
		model, _ := object["model"].(string)
		model = strings.TrimSpace(model)
		if model == "" {
			*messages = append(*messages, label+"条目必须包含非空 model")
			return nil
		}
		matchMode, _ := object["matchMode"].(string)
		matchMode = strings.TrimSpace(matchMode)
		if matchMode == "" {
			matchMode = accountscore.SupportMatchModeExact
		}
		if matchMode != accountscore.SupportMatchModeExact && matchMode != accountscore.SupportMatchModePrefix {
			*messages = append(*messages, label+"条目 matchMode 必须是 exact 或 prefix")
			return nil
		}
		items = append(items, accountscore.SupportedModelInput{Model: model, MatchMode: matchMode})
	}
	return items
}

func ImportOptionalHealthCheckEndpointModeField(record map[string]any, key, label string, messages *[]string) string {
	value, exists := record[key]
	if !exists {
		return ""
	}
	text, ok := value.(string)
	if ok && accountscore.AccountHealthCheckEndpointModes[text] {
		return text
	}
	*messages = append(*messages, label+"必须是支持的 JSON 或 Streaming 请求形态")
	return ""
}

func ImportOptionalTagsField(record map[string]any, key, label string, messages *[]string) []string {
	value, exists := record[key]
	if !exists {
		return nil
	}
	list, ok := value.([]any)
	if !ok {
		*messages = append(*messages, label+"必须是字符串数组")
		return nil
	}
	items := []string{}
	seen := map[string]bool{}
	for _, item := range list {
		text, ok := item.(string)
		if !ok {
			*messages = append(*messages, label+"必须是字符串数组")
			return nil
		}
		tagName := strings.Join(strings.Fields(text), " ")
		if tagName == "" {
			continue
		}
		if len([]rune(tagName)) > accountscore.MaxTagNameLength {
			*messages = append(*messages, label+"单个标签不能超过 40 个字符")
			return nil
		}
		if seen[tagName] {
			continue
		}
		seen[tagName] = true
		items = append(items, tagName)
	}
	if len(items) > accountscore.MaxTagsPerAccount {
		*messages = append(*messages, label+"单个账户最多配置 24 个标签")
		return nil
	}
	return items
}

func ImportOptionalDateTimeField(record map[string]any, key, label string, messages *[]string) string {
	value, exists := record[key]
	if !exists {
		return ""
	}
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		*messages = append(*messages, label+"必须是有效时间字符串")
		return ""
	}
	canonical, valid := accountscore.CanonicalRFC3339(text)
	if !valid {
		*messages = append(*messages, label+"必须是有效时间字符串")
		return ""
	}
	return canonical
}

// ImportModelMappingsField 解析导入包账户的 modelMappings（自定义模型与模型
// 映射设计 §11.5）：v2 条目键 sourceModel / sourceMatchMode /
// sourceEndpointFamily / targetSupportedModel / targetEndpointFamily /
// enabled（目标连接由写侧按账户唯一启用连接解析，不接受连接键）；v1 条目键
// sourceModel / sourceEndpointFamily / upstreamModel / upstreamEndpointFamily
// ——upstreamModel 按本账户支持项名字解析（导入按字面视为支持项原名，不做
// 名字猜测），读取时改写到 TargetSupportedModel / TargetEndpointFamily。两版
// 共同：恒等条目丢弃、自然键去重、matchMode 省略 exact；矩阵/遮蔽/目标支持项
// 校验统一在写侧事务内（validateAndResolveModelMappings）执行。
func ImportModelMappingsField(record map[string]any, key, label string, messages *[]string, documentVersion int) []accountscore.ModelMapping {
	value, exists := record[key]
	if !exists {
		return nil
	}
	list, ok := value.([]any)
	if !ok {
		*messages = append(*messages, label+"必须是模型映射数组")
		return nil
	}
	output := []accountscore.ModelMapping{}
	seenSources := map[string]bool{}
	for _, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			*messages = append(*messages, label+"条目必须是对象")
			return nil
		}
		var mapping accountscore.ModelMapping
		if documentVersion >= 2 {
			mapping = accountscore.ModelMapping{
				SourceModel:          ImportMappingText(entry["sourceModel"]),
				SourceMatchMode:      ImportMappingText(entry["sourceMatchMode"]),
				SourceEndpointFamily: ImportMappingSourceFamily(entry["sourceEndpointFamily"]),
				TargetSupportedModel: ImportMappingText(entry["targetSupportedModel"]),
				TargetEndpointFamily: ImportMappingUpstreamFamily(entry["targetEndpointFamily"]),
			}
			if mapping.SourceModel == "" || mapping.SourceEndpointFamily == "" || mapping.TargetSupportedModel == "" || mapping.TargetEndpointFamily == "" {
				*messages = append(*messages, label+"条目必须包含 sourceModel、sourceEndpointFamily、targetSupportedModel 和 targetEndpointFamily")
				return nil
			}
		} else {
			sourceModel := ImportMappingText(entry["sourceModel"])
			sourceFamily := ImportMappingSourceFamily(entry["sourceEndpointFamily"])
			upstreamModel := ImportMappingText(entry["upstreamModel"])
			upstreamFamily := ImportMappingUpstreamFamily(entry["upstreamEndpointFamily"])
			if sourceModel == "" || sourceFamily == "" || upstreamModel == "" || upstreamFamily == "" {
				*messages = append(*messages, label+"条目必须包含 sourceModel、sourceEndpointFamily、upstreamModel 和 upstreamEndpointFamily")
				return nil
			}
			// v1 读取规则：upstreamModel/upstreamEndpointFamily 字面视为支持项
			// 原名与目标族（§11.5），写入 v27 目标侧字段；预览/执行链经
			// validateAndResolveModelMappings 按「目标必须属于本账户支持项」
			// 拒绝悬空名字。
			mapping = accountscore.ModelMapping{
				SourceModel:          sourceModel,
				SourceEndpointFamily: sourceFamily,
				TargetSupportedModel: upstreamModel,
				TargetEndpointFamily: upstreamFamily,
			}
		}
		if mapping.SourceModel == mapping.TargetSupportedModel && mapping.SourceEndpointFamily == mapping.TargetEndpointFamily {
			continue
		}
		sourceKey := mapping.SourceEndpointFamily + "\n" + mapping.SourceModel
		if seenSources[sourceKey] {
			*messages = append(*messages, label+"不能重复配置同一个 sourceModel 和 sourceEndpointFamily："+mapping.SourceModel+" / "+mapping.SourceEndpointFamily)
			return nil
		}
		seenSources[sourceKey] = true
		enabled := true
		if raw, ok := entry["enabled"].(bool); ok {
			enabled = raw
		}
		mapping.Enabled = &enabled
		output = append(output, mapping)
	}
	return output
}

// importLegacyConnection 是 v1/v2 导入包的连接线索（v3 已改为账户行
// protocolFamily + baseUrl）。旧包只含 API Key 账户；OAuth 行在解析层已被
// 明确拒绝。
type importLegacyConnection struct {
	preset  string
	baseURL string
}

// ImportLegacyConnectionsField 解析旧包的 connections 数组：只读取
// connectionPresetCode 与 baseUrl 两项作为协议/地址线索，其余连接维度
// （endpointModes/enabled）由服务端按协议族自动派生，不再信任包内声明。
func ImportLegacyConnectionsField(record map[string]any, key, label string, messages *[]string) []importLegacyConnection {
	value, exists := record[key]
	if !exists || value == nil {
		return nil
	}
	list, ok := value.([]any)
	if !ok {
		*messages = append(*messages, label+"必须是连接对象数组")
		return nil
	}
	output := []importLegacyConnection{}
	for _, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			*messages = append(*messages, label+"条目必须是对象")
			return nil
		}
		preset, _ := entry["connectionPresetCode"].(string)
		baseURL, _ := entry["baseUrl"].(string)
		preset = strings.TrimSpace(preset)
		baseURL = strings.TrimSpace(baseURL)
		if preset == "" || baseURL == "" {
			*messages = append(*messages, label+"条目必须包含 connectionPresetCode 与 baseUrl")
			return nil
		}
		output = append(output, importLegacyConnection{preset: preset, baseURL: baseURL})
	}
	return output
}

func ImportMappingText(value any) string {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(text)
}

func ImportMappingSourceFamily(value any) string {
	switch text := value.(type) {
	case string:
		switch text {
		case "chat_completions", "responses", "messages", "generate_content", "stream_generate_content":
			return text
		}
	}
	return ""
}

func ImportMappingUpstreamFamily(value any) string {
	switch text := value.(type) {
	case string:
		switch text {
		case "chat_completions", "responses", "messages", "generate_content":
			return text
		}
	}
	return ""
}

func NormalizeImportStatus(value any) string {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	switch text {
	case "active", "pending_test", "disabled":
		return text
	default:
		return ""
	}
}

// ---- proxy planning (account-import-proxy-plan.ts) ----

var importProxyKeys = map[string]bool{
	"ref": true, "name": true, "type": true, "host": true, "port": true,
	"username": true, "password": true, "description": true, "enabled": true,
}

func NormalizeImportProxyType(value any) string {
	text := strings.ToLower(sourceText(value))
	switch text {
	case "http", "https", "socks5", "socks5h":
		return text
	default:
		return ""
	}
}

func (s *Service) planImportProxies(ctx context.Context, rawProxies []any, planCtx *importPlanContext) ([]importProxyPlan, map[string]*importProxyPlan) {
	plans := make([]importProxyPlan, 0, len(rawProxies))
	for index, raw := range rawProxies {
		plans = append(plans, s.planImportProxy(ctx, raw, index+1, planCtx))
	}
	proxyByRef := map[string]*importProxyPlan{}
	for index := range plans {
		ref := plans[index].source.ref
		if ref == "" {
			continue
		}
		if _, taken := proxyByRef[ref]; taken {
			plans[index].item.Action = ImportActionFailed
			plans[index].item.Messages = append(plans[index].item.Messages, "代理 ref 重复："+ref)
			continue
		}
		proxyByRef[ref] = &plans[index]
	}
	return plans, proxyByRef
}

func (s *Service) planImportProxy(ctx context.Context, value any, index int, planCtx *importPlanContext) importProxyPlan {
	plan := importProxyPlan{
		source: normalizedImportProxy{index: index, enabled: true},
		item:   ImportProxyItem{Index: index, Action: ImportActionCreate, Messages: []string{}, Warnings: []string{}},
	}
	record, ok := value.(map[string]any)
	if !ok {
		plan.item.Action = ImportActionFailed
		plan.item.Messages = append(plan.item.Messages, "代理配置必须是对象")
		return plan
	}
	messages := &plan.item.Messages
	appendUnknownImportFields(record, importProxyKeys, "代理配置", messages)
	plan.source.ref = ImportOptionalTextField(record, "ref", "代理 ref", messages)
	plan.source.name = ImportOptionalTextField(record, "name", "代理名称", messages)
	proxyTypeInput := ImportOptionalTextField(record, "type", "代理 type", messages)
	if proxyTypeInput != "" {
		plan.source.proxyType = NormalizeImportProxyType(proxyTypeInput)
		if plan.source.proxyType == "" {
			plan.item.Messages = append(plan.item.Messages, "代理 type 不支持："+proxyTypeInput)
		}
	}
	plan.source.host = ImportOptionalTextField(record, "host", "代理 host", messages)
	plan.source.port = ImportOptionalPositiveIntegerField(record, "port", "代理 port", messages)
	plan.source.username = ImportOptionalTextField(record, "username", "代理 username", messages)
	plan.source.password = ImportOptionalTextField(record, "password", "代理 password", messages)
	plan.source.description = ImportOptionalTextField(record, "description", "代理 description", messages)
	if enabled := ImportOptionalBooleanField(record, "enabled", "代理 enabled", messages); enabled != nil {
		plan.source.enabled = *enabled
	}
	plan.item.Ref = TextPointerOrNil(plan.source.ref)
	plan.item.Name = TextPointerOrNil(plan.source.name)

	if plan.source.ref == "" {
		plan.item.Messages = append(plan.item.Messages, "代理 ref 不能为空")
	}
	if plan.source.name == "" {
		plan.item.Messages = append(plan.item.Messages, "代理名称不能为空")
	}
	if proxyTypeInput == "" {
		plan.item.Messages = append(plan.item.Messages, "代理 type 不能为空")
	}
	if plan.source.host == "" {
		plan.item.Messages = append(plan.item.Messages, "代理 host 不能为空")
	}
	if plan.source.port < 1 || plan.source.port > 65535 {
		plan.item.Messages = append(plan.item.Messages, "代理 port 必须是 1 到 65535 的整数")
	}
	existing := s.findImportProxyOptionByName(ctx, plan.source.name, planCtx)
	if existing != nil {
		plan.item.Action = ImportActionReuse
		plan.item.ProxyProfileID = &existing.id
	} else if !canCreateImportProxy(planCtx, &plan.item) {
		if len(plan.item.Messages) > 0 {
			plan.item.Action = ImportActionFailed
		} else {
			plan.item.Action = ImportActionSkip
		}
	}
	if len(plan.item.Messages) > 0 {
		plan.item.Action = ImportActionFailed
	}
	if plan.item.ProxyProfileID != nil {
		plan.proxyProfileID = *plan.item.ProxyProfileID
	}
	return plan
}

func canCreateImportProxy(planCtx *importPlanContext, item *ImportProxyItem) bool {
	if !planCtx.createMissingProxies() {
		item.Warnings = append(item.Warnings, "当前导入选项未启用代理创建")
		return false
	}
	if !planCtx.access.IsAdmin {
		item.Messages = append(item.Messages, "用户侧导入不能创建代理，请由管理员先创建代理")
		return false
	}
	return true
}

// findImportProxyOptionByName mirrors findProxyOptionByName: enabled proxies
// only, exact trimmed-name match.
func (s *Service) findImportProxyOptionByName(ctx context.Context, name string, planCtx *importPlanContext) *ImportProxyOption {
	key := strings.TrimSpace(name)
	if key == "" {
		return nil
	}
	// planCtx 可能为 nil（createImportProxy 的重复名回退以 nil 调用），
	// 既不能解引用其缓存，也不投递查询结果到缓存。
	if planCtx != nil && planCtx.proxyLookup != nil {
		if existing, ok := planCtx.proxyLookup[key]; ok {
			return existing
		}
	}
	var id string
	// proxy_profiles.enabled 在 PostgreSQL 为 boolean：扫描用 bool，
	// enabled 过滤放到 Go 侧（SQL 里 `enabled = 1` 会因 boolean 与 integer
	// 比较直接报错）。
	var enabled bool
	err := s.store.DB().QueryRowContext(ctx, s.store.Bind(`SELECT id, enabled FROM `+s.store.Table("proxy_profiles")+`
		WHERE name = ?
		ORDER BY updated_at DESC, id ASC
		LIMIT 1`), key).Scan(&id, &enabled)
	var option *ImportProxyOption
	if err == nil {
		if enabled {
			option = &ImportProxyOption{id: id, name: key, enabled: true}
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		option = nil
	}
	if planCtx == nil {
		return option
	}
	if planCtx.proxyLookup == nil {
		planCtx.proxyLookup = map[string]*ImportProxyOption{}
	}
	planCtx.proxyLookup[key] = option
	return option
}

// FindImportProxyByID mirrors findProxy: global id lookup, enabled is checked
// by the caller.
func (s *Service) FindImportProxyByID(ctx context.Context, id string) (*ImportProxyOption, error) {
	// proxy_profiles.enabled 在 PostgreSQL 为 boolean，扫描目标用 bool 对齐
	// 驱动类型。
	var row struct {
		id      string
		name    string
		enabled bool
	}
	err := s.store.DB().QueryRowContext(ctx, s.store.Bind(`SELECT id, name, enabled FROM `+s.store.Table("proxy_profiles")+`
		WHERE id = ? LIMIT 1`), id).Scan(&row.id, &row.name, &row.enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ImportProxyOption{id: row.id, name: row.name, enabled: row.enabled}, nil
}

// ImportPoolOption 是导入链的代理池只读引用（代理池设计 §8.4）：全局 id
// 查找，enabled 由调用方判定。
type ImportPoolOption struct {
	id      string
	name    string
	enabled bool
}

// FindImportPoolByID mirrors FindImportProxyByID for proxy_pools（§8.4）：
// 第一版导入只引用已存在池，不创建。
func (s *Service) FindImportPoolByID(ctx context.Context, id string) (*ImportPoolOption, error) {
	// proxy_pools.enabled 在 PostgreSQL 为 boolean，扫描目标用 bool 对齐驱动
	// 类型。
	var row struct {
		id      string
		name    string
		enabled bool
	}
	err := s.store.DB().QueryRowContext(ctx, s.store.Bind(`SELECT id, name, enabled FROM `+s.store.Table("proxy_pools")+`
		WHERE id = ? LIMIT 1`), id).Scan(&row.id, &row.name, &row.enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ImportPoolOption{id: row.id, name: row.name, enabled: row.enabled}, nil
}

// importProxyPoolRefID 解析导出侧 proxyPoolRef 引用（"proxy-pool-<id>"）为
// 池 ID；非该形态返回空串由调用方按无效引用报错。
func importProxyPoolRefID(ref string) string {
	const prefix = "proxy-pool-"
	if !strings.HasPrefix(ref, prefix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(ref, prefix))
}

// ---- account planning (account-import-account-plan.ts) ----

var importAccountKeys = map[string]bool{
	"ref": true, "name": true, "providerCode": true,
	// v3 契约：协议族单选 + 唯一连接 baseUrl + 能力域；v4 增 protocolFace
	//（一个账户恰好一个协议，chat 行必填）。
	"protocolFamily": true, "protocolFace": true, "protocols": true, "testProtocol": true,
	"baseUrl": true, "capabilityDomain": true,
	// v1/v2 兼容键：type 仅接受 api_key（OAuth 行明确拒绝）；
	// providerProtocolProfileId / connections / healthCheckConnectionPresetCode /
	// healthCheckEndpointMode 只作为旧包连接与检查形态线索读取，端点形态最终由
	// registry 自动派生。
	"providerProtocolProfileId": true,
	"type":                      true, "status": true, "credentials": true, "groupId": true, "groupName": true,
	"proxyRef": true, "proxyProfileId": true, "concurrencyLimit": true, "rpmLimit": true, "priority": true,
	"superPriorityEnabled": true, "fallbackEnabled": true, "supportedModels": true,
	"healthCheckModel": true, "healthCheckEndpointMode": true,
	"temporaryUnavailableContinuousProbeEnabled": true, "backgroundProbeEnabled": true,
	"modelMappings": true, "tags": true,
	"accountExpiresAt": true, "availabilitySchedule": true, "notes": true,
	// B1 断点批（设计 §8 wire schema）：连接集合与健康检查三件套的连接维度入参。
	"connections": true, "healthCheckConnectionPresetCode": true,
	// 代理池设计 §8.4 导入协议：账户字段 proxyPoolRef/proxyPoolId 与
	// proxyRef/proxyProfileId 互斥；只引用已存在且 enabled 的池，缺失/停用
	// 明确失败（不静默丢绑、不直连）。
	"proxyPoolRef": true, "proxyPoolId": true,
}

func (s *Service) planImportAccount(ctx context.Context, value any, index int, planCtx *importPlanContext,
	proxyByRef map[string]*importProxyPlan, groupIDsByKey map[string]string, groupNamesToCreate map[string]ImportGroupCreatePlan,
) (importAccountPlan, error) {
	plan := importAccountPlan{
		item: ImportItem{Index: index, Action: ImportActionCreate, Messages: []string{}, Warnings: []string{}},
	}
	source := &plan.source
	source.index = index
	source.status = "active"
	source.credentials = accountscore.Credentials{}
	source.priority = -1
	source.Messages = &plan.item.Messages

	record, ok := value.(map[string]any)
	if !ok {
		plan.item.Action = ImportActionFailed
		plan.item.Messages = append(plan.item.Messages, "账户配置必须是对象")
		return plan, nil
	}
	messages := &plan.item.Messages
	appendUnknownImportFields(record, importAccountKeys, "账户配置", messages)
	source.ref = ImportOptionalTextField(record, "ref", "账户 ref", messages)
	source.name = ImportOptionalTextField(record, "name", "账户名称", messages)
	source.providerCode = ImportOptionalTextField(record, "providerCode", "账户 providerCode", messages)
	if source.providerCode == "" {
		source.Push("账户 providerCode 不能为空")
	}
	// v3 协议族单选；大小写归一由 resolveImportAccountConnection 统一校验。
	source.protocolFamily = strings.ToLower(ImportOptionalTextField(record, "protocolFamily", "账户 protocolFamily", messages))
	// v1/v2 兼容：OAuth 账户已退役，仅接受 API Key 行；缺省 type 视为 v3。
	if typeInput := ImportOptionalTextField(record, "type", "账户 type", messages); typeInput != "" && typeInput != "api_key" {
		source.Push("OAuth 账户已退役：导入包仅支持 API Key 账户（type=api_key）")
	}
	if rawStatus := ImportOptionalTextField(record, "status", "账户 status", messages); rawStatus != "" {
		if normalized := NormalizeImportStatus(rawStatus); normalized != "" {
			source.status = normalized
		} else {
			source.Push("账户状态不支持：" + rawStatus)
		}
	} else if source.backgroundProbeEnabled != nil && !*source.backgroundProbeEnabled {
		// 手动模式导入缺省状态（总开关设计 §8，2026-10-30 决策）：默认停用
		// 保留「凭据未验证」安全门，预览消息提示手动启用；普通导入仍要求
		// 显式 status（行为零变化）。
		source.status = "disabled"
		source.Push("后台自动探测已关闭：账户将导入为停用，凭据验证后请手动启用")
	} else {
		source.Push("账户 status 不能为空")
	}
	source.groupID = ImportOptionalTextField(record, "groupId", "账户 groupId", messages)
	source.groupName = ImportOptionalTextField(record, "groupName", "账户 groupName", messages)
	source.proxyRef = ImportOptionalTextField(record, "proxyRef", "账户 proxyRef", messages)
	source.proxyProfileID = ImportOptionalTextField(record, "proxyProfileId", "账户 proxyProfileId", messages)
	// 代理池导入引用（代理池设计 §8.4）：与 proxyRef/proxyProfileId 互斥。
	source.proxyPoolRef = ImportOptionalTextField(record, "proxyPoolRef", "账户 proxyPoolRef", messages)
	source.proxyPoolID = ImportOptionalTextField(record, "proxyPoolId", "账户 proxyPoolId", messages)
	source.concurrencyLimit = ImportOptionalPositiveIntegerField(record, "concurrencyLimit", "账户 concurrencyLimit", messages)
	// 每分钟请求上限（设计 §6.4 导入协议）：可选非负整数，0 = 不限制，缺失落 0；
	// 超 int4 上界按字段错误拒绝（DR-37），不能等到落库变成 500。
	source.rpmLimit = ImportOptionalNonNegativeIntegerField(record, "rpmLimit", "账户 rpmLimit", messages)
	if source.rpmLimit > accountscore.MaxRPMLimit {
		source.Push(fmt.Sprintf("账户 rpmLimit 不能超过 %d", accountscore.MaxRPMLimit))
		source.rpmLimit = -1
	}
	source.priority = ImportOptionalNonNegativeIntegerField(record, "priority", "账户 priority", messages)
	source.superPriorityEnabled = ImportOptionalBooleanField(record, "superPriorityEnabled", "账户 superPriorityEnabled", messages)
	source.fallbackEnabled = ImportOptionalBooleanField(record, "fallbackEnabled", "账户 fallbackEnabled", messages)
	// supportedModels 按文档协议版本分路（§11.5）：v2 = {model, matchMode}
	// 对象数组（省略时由 validateImportModelCatalogFields 按 registry 默认
	// 回填）；v1 = 字符串数组（逐项 exact，省略保持 v1 语义由 registry 默认
	// 回填落库）。supportedModels 是名字投影；supportedModelItems 携带模式。
	if planCtx.documentVersion >= 2 {
		source.supportedModelItems = ImportOptionalSupportModelItemsField(record, "supportedModels", "账户 supportedModels", messages)
		for _, item := range source.supportedModelItems {
			source.supportedModels = append(source.supportedModels, item.Model)
		}
	} else {
		source.supportedModels = ImportOptionalStringArrayField(record, "supportedModels", "账户 supportedModels", messages)
		for _, model := range source.supportedModels {
			source.supportedModelItems = append(source.supportedModelItems, accountscore.SupportedModelInput{Model: model, MatchMode: accountscore.SupportMatchModeExact})
		}
	}
	source.healthCheckModel = ImportOptionalTextField(record, "healthCheckModel", "账户 healthCheckModel", messages)
	// v3：baseUrl 位于账户行（唯一连接）。旧包兼容：connections[0].baseUrl，
	// 再退凭据 base_url（历史导入包把连接写在 connections 与 credentials 两处）。
	source.baseURL = ImportOptionalTextField(record, "baseUrl", "账户 baseUrl", messages)
	legacyProfileID := ImportOptionalTextField(record, "providerProtocolProfileId", "账户 providerProtocolProfileId", messages)
	// v3 的账户行只允许 protocolFamily + baseUrl；旧连接/档案键在 v3 明确拒绝，
	// v1/v2 为 API Key 旧包保留读取兼容。
	if planCtx.documentVersion >= 3 {
		for _, retiredKey := range []string{"providerProtocolProfileId", "connections", "healthCheckConnectionPresetCode", "healthCheckEndpointMode"} {
			value, exists := record[retiredKey]
			if !exists || value == nil {
				continue
			}
			switch typed := value.(type) {
			case string:
				if strings.TrimSpace(typed) == "" {
					continue
				}
			case []any:
				if len(typed) == 0 {
					continue
				}
			}
			source.Push("账户导入 v3 不再接收 " + retiredKey + "：请改用 protocolFamily + baseUrl")
		}
	}
	legacyConnections := ImportLegacyConnectionsField(record, "connections", "账户 connections", messages)
	if len(legacyConnections) > 1 {
		source.Push("账户 connections 必须恰好一条：账户只支持一个上游连接（一个 Base URL）")
	}
	if len(legacyConnections) == 1 {
		if source.connectionPreset == "" {
			source.connectionPreset = legacyConnections[0].preset
		}
		if source.baseURL == "" {
			source.baseURL = legacyConnections[0].baseURL
		}
	}
	if strings.TrimSpace(legacyProfileID) != "" {
		profilePreset, ok := contracts.PresetForProfileID(strings.TrimSpace(legacyProfileID))
		if !ok {
			// 已退役档案（如 profile_glm_coding_openai_v1）不能静默回落到通用
			// 端点：Coding Plan Key 与通用端点语义不同，必须由用户显式改包。
			source.Push("账户 providerProtocolProfileId 无法识别或已退役：" + legacyProfileID)
		} else {
			if source.connectionPreset != "" && source.connectionPreset != profilePreset {
				source.Push("账户 providerProtocolProfileId 与 connections[0].connectionPresetCode 的协议档案不一致")
			}
			if source.connectionPreset == "" {
				source.connectionPreset = profilePreset
			}
		}
	}
	if source.baseURL == "" {
		if credentials, ok := record["credentials"].(map[string]any); ok {
			if text, ok := credentials["base_url"].(string); ok {
				source.baseURL = strings.TrimSpace(text)
			}
		}
	}
	// capabilityDomain（v3）：缺省由凭据声明/chat 推导；显式值必须在词表内。
	if rawDomain := ImportOptionalTextField(record, "capabilityDomain", "账户 capabilityDomain", messages); rawDomain != "" {
		normalized, ok := accountscore.NormalizeAccountCapabilityDomain(rawDomain)
		if !ok {
			source.Push("能力域无效：" + rawDomain)
		} else {
			source.capabilityDomain = normalized
		}
	}
	// Parsed for validation parity only; the column default owns the effective
	// value in this slice.
	source.temporaryUnavailableContinuousProbeEnabled = ImportOptionalBooleanField(record, "temporaryUnavailableContinuousProbeEnabled", "账户 temporaryUnavailableContinuousProbeEnabled", messages)
	// 后台自动探测总开关（总开关设计 §8 导入语义）：显式关闭落手动模式——
	// 缺省状态改停用（保留「凭据未验证」安全门，预览消息提示手动启用），显式
	// 状态仅允许 active / error / disabled，不产生 pending_test。
	source.backgroundProbeEnabled = ImportOptionalBooleanField(record, "backgroundProbeEnabled", "账户 backgroundProbeEnabled", messages)
	source.modelMappings = ImportModelMappingsField(record, "modelMappings", "账户 modelMappings", messages, planCtx.documentVersion)
	// 旧包健康检查连接维度入参仅做键兼容（端点形态与连接由协议单选自动派生）。
	_ = ImportOptionalTextField(record, "healthCheckConnectionPresetCode", "账户 healthCheckConnectionPresetCode", messages)
	source.tags = ImportOptionalTagsField(record, "tags", "账户 tags", messages)
	source.accountExpiresAt = ImportOptionalDateTimeField(record, "accountExpiresAt", "账户 accountExpiresAt", messages)
	if rawSchedule, exists := record["availabilitySchedule"]; exists {
		source.availabilityScheduleRaw = rawSchedule
		if _, err := s.deps.NormalizeSchedule(rawSchedule); err != nil {
			source.Push(AccountScheduleError(err).Error())
		}
	}
	source.notes = ImportOptionalTextField(record, "notes", "账户 notes", messages)
	if credentials, ok := record["credentials"].(map[string]any); ok {
		source.credentials = accountscore.Credentials(credentials)
	}

	plan.item.Ref = TextPointerOrNil(source.ref)
	plan.item.Name = TextPointerOrNil(source.name)
	plan.item.ProviderCode = TextPointerOrNil(source.providerCode)
	plan.item.GroupName = TextPointerOrNil(source.groupName)
	plan.item.GroupID = TextPointerOrNil(source.groupID)
	plan.item.ProxyRef = TextPointerOrNil(source.proxyRef)
	plan.item.ProxyPoolRef = TextPointerOrNil(source.proxyPoolRef)

	// v4 协议：chat 行必填（一个账户恰好一个协议），面先映射协议族再由
	// 协议族 + 域解析唯一 preset 并校验面属于该 preset 声明面。
	source.protocolFace = strings.ToLower(strings.TrimSpace(ImportOptionalTextField(record, "protocolFace", "账户 protocolFace", messages)))
	// 去供应商化加法字段：通用中转账户可携带 protocols（支持协议集合）与
	// testProtocol；缺省按单 protocolFace 兼容旧包。词表/去重在此做计划层预检，
	// 执行链仍由 Store.Create 重验。
	source.testProtocol = strings.ToLower(strings.TrimSpace(ImportOptionalTextField(record, "testProtocol", "账户 testProtocol", messages)))
	for _, raw := range ImportOptionalStringArrayField(record, "protocols", "账户 protocols", messages) {
		face := strings.ToLower(strings.TrimSpace(raw))
		if face == "" {
			continue
		}
		if !contracts.IsProtocolFace(face) || contracts.ProtocolFamilyForFace(face) == "" {
			source.Push("账户 protocols 含非法协议：" + face)
			continue
		}
		if !containsImportString(source.protocols, face) {
			source.protocols = append(source.protocols, face)
		}
	}
	if len(source.protocols) > 0 {
		if source.testProtocol == "" {
			source.testProtocol = source.protocolFace
		}
		if source.testProtocol == "" {
			source.testProtocol = source.protocols[0]
		}
		if !containsImportString(source.protocols, source.testProtocol) {
			source.Push("账户 testProtocol=" + source.testProtocol + " 必须属于 protocols")
		}
	}
	// 能力域先定（显式或旧包凭据声明推导），再由协议族 + 域解析唯一 preset。
	applyImportCapabilityDomain(source)
	resolveImportAccountConnection(source, planCtx.providers)
	validateImportProviderAndBasics(source, planCtx.providers)
	plan.item.ProtocolFamily = TextPointerOrNil(source.protocolFamily)
	plan.item.ProtocolFace = TextPointerOrNil(source.protocolFace)
	plan.item.ProtocolCode = TextPointerOrNil(source.protocolCode)
	plan.item.ProtocolVersion = TextPointerOrNil(source.protocolVersion)
	plan.item.CapabilityDomain = TextPointerOrNil(source.capabilityDomain)

	// Credential normalization (account-import-account-plan.ts:257-277): the
	// normalized record feeds Store.Create; a failure lands as a per-account
	// message and marks the item failed, exactly like the Node plan helper.
	s.normalizeImportAccountCredentials(source)

	// M2 导入严格校验（续）：归一化后的最终声明集必须 ⊆ 推导域允许集
	//（含混合能力包）——冲突以 per-account message 呈现并置 failed
	//（CanImport=false），不静默裁剪；预览与执行共用本计划函数，执行链经
	// Store.Create 重验。
	assertImportCapabilityDomainBounds(source)

	// The endpoint-mode compatibility asserts stay with the model-validation
	// companion slice; the mapping catalog checks landed with the
	// model-catalog-validation slice (model_catalog_validation.go). 请求覆盖
	// 两字段（service_tier_override / reasoning_effort_override）无独立导入
	// 断言臂（2026-10-18 简化定案）：normalizeImportAccountCredentials 的
	// 写入面归一化已执行 token 形状 + 协议族值域校验，执行链经 Store.Create
	// 重验。

	if err := s.validateImportModelCatalogFields(ctx, source, planCtx); err != nil {
		return plan, err
	}
	// 非原生来源（sub2api/cpa/channel 等适配器合成）按适配器契约在
	// supportedModels 终值化后补齐检查模型维度——适配器不读库，无法预知
	// 供应商默认支持模型；连接 preset 与检查形态由协议族/域自动派生。
	if planCtx.sourceMode != ImportSourceNative && len(source.supportedModels) > 0 && source.healthCheckModel == "" {
		source.healthCheckModel = source.supportedModels[0]
	}
	if source.connectionPreset == "" && source.protocolFamily == "" {
		source.Push("账户协议不能为空：请提交 protocolFamily（openai/anthropic/gemini/media）或旧版 connections")
	}
	if source.healthCheckModel == "" {
		source.Push("账户 healthCheckModel 不能为空：健康检查三件套必须显式提交")
	}
	if err := s.resolveImportAccountGroup(ctx, &plan, planCtx, groupIDsByKey, groupNamesToCreate); err != nil {
		return plan, err
	}
	if err := s.resolveImportAccountProxy(ctx, &plan, proxyByRef); err != nil {
		return plan, err
	}
	if len(plan.item.Messages) > 0 {
		plan.item.Action = ImportActionFailed
	}
	return plan, nil
}

// resolveImportAccountConnection 解析账户唯一连接：v3 的 protocolFamily +
// capabilityDomain 唯一确定 registry preset；v1/v2 旧包可按
// providerProtocolProfileId 或 connections[0].connectionPresetCode 明确指定。
// 结果写回 protocolFamily/connectionPreset/protocolCode/protocolVersion，供
// 凭据归一化、映射校验与创建链使用。端点形态不在这里选择——由 preset 在写
// 面自动派生。
// containsImportString 判定导入协议集合是否已含目标值（小集合去重）。
func containsImportString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func resolveImportAccountConnection(source *NormalizedImportAccount, providers map[string]*ImportProvider) {
	provider := providers[source.providerCode]
	if provider == nil || !provider.enabled {
		return
	}
	domain := source.capabilityDomain
	if domain == "" {
		domain = accountscore.CapabilityDomainChat
		source.capabilityDomain = domain
	}
	// 通用中转多协议（去供应商化加法字段）：protocols 非空时只要求测试协议合法
	// 并解析其所属族连接；其它族的连接由 Store.Create 按同一集合重建。
	if source.providerCode == contracts.VendorGeneric && len(source.protocols) > 0 {
		if domain != accountscore.CapabilityDomainChat {
			source.Push("账户 protocols 仅适用于对话域")
			return
		}
		test := source.testProtocol
		if test == "" {
			test = source.protocolFace
		}
		if test == "" {
			test = source.protocols[0]
		}
		if !containsImportString(source.protocols, test) {
			source.Push("账户 testProtocol=" + test + " 必须属于 protocols")
			return
		}
		family := contracts.ProtocolFamilyForFace(test)
		if source.protocolFamily != "" && source.protocolFamily != family {
			source.Push("账户 protocolFamily=" + source.protocolFamily + " 与测试协议 " + test + "（" + family + "）不一致")
			return
		}
		preset, ok := contracts.PresetForDriverDomainFamily(contracts.DriverGeneric, domain, family)
		if !ok {
			source.Push("协议 " + family + " 在通用中转账户的 " + domain + " 能力域不可用")
			return
		}
		code, version, ok := importProtocolForPreset(preset)
		if !ok {
			source.Push("账户连接协议无法识别：" + preset)
			return
		}
		source.protocolFace = test
		source.testProtocol = test
		source.protocolFamily = family
		source.connectionPreset = preset
		source.protocolCode = code
		source.protocolVersion = version
		return
	}
	// v4 协议（一个账户恰好一个协议）：chat 行 protocolFace 必填并映射协议族
	//（显式 protocolFamily 与面映射不一致即失败）；五域协议 = 域名，入参面只
	// 接受空或等于域名。
	if domain == accountscore.CapabilityDomainChat {
		if source.protocolFace == "" {
			source.Push("账户 protocolFace 必填：一个账户恰好一个协议（chat_completions / responses / messages / generate_content），请补齐后重新导入")
			return
		}
		faceFamily := contracts.ProtocolFamilyForFace(source.protocolFace)
		if faceFamily == "" {
			source.Push("账户 protocolFace=" + source.protocolFace + " 不是合法协议（chat_completions / responses / messages / generate_content）")
			return
		}
		if source.protocolFamily != "" && source.protocolFamily != faceFamily {
			source.Push("账户 protocolFamily=" + source.protocolFamily + " 与协议 protocolFace=" + source.protocolFace + "（" + faceFamily + "）不一致")
			return
		}
		source.protocolFamily = faceFamily
	} else {
		if source.protocolFace != "" && source.protocolFace != domain {
			source.Push("账户 protocolFace=" + source.protocolFace + " 与能力域 " + domain + " 不一致（五域协议由能力域唯一决定）")
			return
		}
		source.protocolFace = domain
	}
	driver := source.providerCode
	preset := source.connectionPreset
	if preset != "" {
		// 旧包显式连接：必须与供应商/能力域矩阵匹配。
		if !contracts.IsAllowedConnectorCombo(driver, preset, domain) {
			source.Push("账户连接协议 " + preset + " 不属于供应商 " + source.providerCode + " 的 " + domain + " 能力域")
			source.connectionPreset = ""
			return
		}
		family, ok := contracts.ProtocolFamilyForPreset(preset)
		if !ok {
			source.Push("账户连接协议无法识别：" + preset)
			source.connectionPreset = ""
			return
		}
		if source.protocolFamily != "" && source.protocolFamily != family {
			source.Push("账户 protocolFamily=" + source.protocolFamily + " 与连接协议档案 " + preset + "（" + family + "）不一致")
			return
		}
		source.protocolFamily = family
	} else {
		family := source.protocolFamily
		if family == "" {
			// 缺省协议族取 vendor 新建默认连接 preset 的族，不能按 registry
			// 字典序取首族（DeepSeek / GLM / Moonshot 的 Anthropic 档在前）。
			if defaultPreset := contracts.DefaultProtocolProfileForVendor(source.providerCode); defaultPreset != "" {
				if defaultFamily, ok := contracts.ProtocolFamilyForPreset(defaultPreset); ok &&
					contracts.IsAllowedProtocolFamily(driver, domain, defaultFamily) {
					family = defaultFamily
				}
			}
		}
		if family == "" {
			families := contracts.ProtocolFamiliesForDriverDomain(driver, domain)
			if len(families) == 0 {
				source.Push(accountscore.CapabilityDomainUnsupportedError(source.providerCode, domain).Error())
				return
			}
			family = families[0]
		}
		resolved, ok := contracts.PresetForDriverDomainFamily(driver, domain, family)
		if !ok {
			source.Push("协议 " + family + " 在供应商 " + source.providerCode + " 的 " + domain + " 能力域不可用")
			return
		}
		source.protocolFamily = family
		preset = resolved
	}
	code, version, ok := importProtocolForPreset(preset)
	if !ok {
		source.Push("账户连接协议无法识别：" + preset)
		return
	}
	if domain == accountscore.CapabilityDomainChat && !contracts.IsDeclaredProtocolFace(preset, source.protocolFace) {
		source.Push("账户 protocolFace=" + source.protocolFace + " 不属于供应商 " + source.providerCode + " 的协议档案 " + preset)
		return
	}
	source.connectionPreset = preset
	source.protocolCode = code
	source.protocolVersion = version
}

// normalizeImportAccountCredentials mirrors the credential normalization block
// of account-import-account-plan.ts: normalize the raw credentials with the
// resolved preset context, push the failure as a per-account message and keep
// the raw record untouched (Store.Create re-normalizes for the write).
// 端点形态自动派生：chat 域一律以 registry 允许集落库（与创建链同源），不
// 信任导入包内的 supported_endpoint_modes；五域不落该键。
func (s *Service) normalizeImportAccountCredentials(source *NormalizedImportAccount) {
	if source.connectionPreset == "" || source.capabilityDomain == "" {
		return
	}
	seeded := source.credentials
	if !accountscore.EndpointModesDeclarationRetired(source.capabilityDomain) {
		// 所选协议的完整能力集（与创建链 resolveCreateConnection 同源）。
		allowed := contracts.ProtocolFaceModes(source.connectionPreset, source.protocolFace)
		if len(allowed) == 0 {
			source.Push(accountscore.CapabilityDomainUnsupportedError(source.providerCode, source.capabilityDomain).Error())
			return
		}
		copied := accountscore.Credentials{}
		for key, value := range source.credentials {
			copied[key] = value
		}
		copied["supported_endpoint_modes"] = accountscore.AnySlice(allowed)
		seeded = copied
	}
	if source.baseURL != "" {
		copied := accountscore.Credentials{}
		for key, value := range seeded {
			copied[key] = value
		}
		copied["base_url"] = source.baseURL
		seeded = copied
	}
	normalized, err := s.deps.NormalizeCredentialsForWrite(seeded, &accountscore.EndpointModeDefaultContext{
		ProviderCode:     source.providerCode,
		Preset:           source.connectionPreset,
		CapabilityDomain: source.capabilityDomain,
	})
	if err != nil {
		source.Push(err.Error())
		return
	}
	source.credentials = normalized
}

// applyImportCapabilityDomain 解析包内账户能力域：v3 显式 capabilityDomain
// 优先；v1/v2 旧包按凭据 supported_endpoint_modes 声明推导（ModesOK 用
// DeriveDomain，缺失视为 chat）。五域声明面退役：推导为五域时仅保留域，
// 落库凭据剥离 supported_endpoint_modes 键（历史/混合输入一并清理）。
func applyImportCapabilityDomain(source *NormalizedImportAccount) {
	if source.capabilityDomain != "" {
		stripRetiredImportEndpointModes(source)
		return
	}
	reading := capabilitydomain.ParseEndpointModes(map[string]any(source.credentials))
	var derived capabilitydomain.Domain
	switch reading.Status {
	case capabilitydomain.ModesOK:
		derived = capabilitydomain.DeriveDomain(reading.Modes)
	case capabilitydomain.ModesMissing:
		derived = capabilitydomain.DomainChat
	default:
		return
	}
	source.capabilityDomain = string(derived)
	stripRetiredImportEndpointModes(source)
}

func stripRetiredImportEndpointModes(source *NormalizedImportAccount) {
	if !accountscore.EndpointModesDeclarationRetired(source.capabilityDomain) {
		return
	}
	stripped := accountscore.Credentials{}
	for key, value := range source.credentials {
		if key == "supported_endpoint_modes" {
			continue
		}
		stripped[key] = value
	}
	source.credentials = stripped
}

// assertImportCapabilityDomainBounds 校验归一化后的最终声明集 ⊆ 该 preset 的
// 允许集（越界以 per-account message 报冲突，不静默裁剪）。五域不落声明集，
// 域开通由执行链 Store.Create 的矩阵门承担。
func assertImportCapabilityDomainBounds(source *NormalizedImportAccount) {
	if source.capabilityDomain == "" || source.connectionPreset == "" ||
		accountscore.EndpointModesDeclarationRetired(source.capabilityDomain) {
		return
	}
	allowed := accountscore.AllowedEndpointModes(source.capabilityDomain, source.providerCode, source.connectionPreset)
	if len(allowed) == 0 {
		source.Push(accountscore.CapabilityDomainUnsupportedError(source.providerCode, source.capabilityDomain).Error())
		return
	}
	declared := StoredEndpointModes(source.credentials["supported_endpoint_modes"])
	if outliers := accountscore.OutOfDomainModes(declared, allowed); len(outliers) > 0 {
		source.Push(accountscore.CapabilityDomainOutlierError(source.capabilityDomain, outliers).Error())
	}
}

// validateImportProviderAndBasics mirrors validateImportProviderAndBasics.
func validateImportProviderAndBasics(source *NormalizedImportAccount, providers map[string]*ImportProvider) {
	if source.name == "" {
		source.Push("账户名称不能为空")
	}
	provider := providers[source.providerCode]
	if provider == nil {
		source.Push("不支持的供应商：" + source.providerCode)
	} else if !provider.enabled {
		source.Push("供应商已停用：" + source.providerCode)
	}
	if source.status != "active" && source.status != "pending_test" && source.status != "disabled" {
		source.Push("账户状态仅支持 active、pending_test 或 disabled")
	}
	// 手动模式导入不产生 pending_test（总开关设计 §8 二态健康状态）：显式
	// 关闭与显式 pending_test 的组合按 per-account message 失败。
	if source.backgroundProbeEnabled != nil && !*source.backgroundProbeEnabled && source.status == "pending_test" {
		source.Push("手动模式账户状态仅支持 active 或 disabled")
	}
	if source.concurrencyLimit != 0 && source.concurrencyLimit < 1 {
		source.Push("concurrencyLimit 必须大于 0")
	}
	// rpmLimit 无独立断言臂（设计 §6.4）：可选非负整数由
	// ImportOptionalNonNegativeIntegerField 解析即校验（非法形态已按消息上报），
	// 键缺失保持 -1 哨兵落列 0，与 priority 同款语义。
	if source.accountExpiresAt != "" {
		if _, valid := accountscore.CanonicalRFC3339(source.accountExpiresAt); !valid {
			source.Push("accountExpiresAt 必须是有效时间字符串")
		}
	}
}

// validateImportModelCatalogFields 是导入计划的支持项/检查模型/映射统一校验
// （自定义模型与模型映射设计 §11.5；P2b2 registry 默认名收编）：
//   - supportedModels 省略（v1/v2 同语义）按 registry vendor × domain
//     默认 exact 具体名回填一次（回填即终值，运行时不派生）；registry 无默认
//     该账户预览失败 → 整份导入不可确认（CanImport=false，all-or-nothing）；
//   - 集合校验经 ValidateSupportModelSet 端口（buildSupportModelSet 同源：
//     语法/去重/上限/非空/exact 锚点），不再做目录断言（目录不是门禁 §3）；
//   - healthCheckModel 显式提交必须是最终集合 exact 项；v2 省略按 registry
//     默认 exact ∩ 集合、再退首个 exact 派生，无 exact 该账户失败；v1 省略
//     保持原语义（尾段「三件套必须显式提交」拒绝）；
//   - modelMappings 经 ValidateModelMappings 端口
//     （validateAndResolveModelMappings 同源：矩阵/遮蔽/目标支持项/自然键），
//     以包内唯一连接的 endpointModes 喂参；连接数 ≠ 1 的账户由尾段连接校验
//     失败，此处跳过映射校验（避免用不成立的连接事实喂参）。
func (s *Service) validateImportModelCatalogFields(ctx context.Context, source *NormalizedImportAccount, planCtx *importPlanContext) error {
	if source.providerCode == "" || planCtx.providers[source.providerCode] == nil || planCtx.targetOwner == "" {
		return nil
	}
	// registry 默认回填（v2 省略 + v1 省略同语义）：回填一次并落库。
	if len(source.supportedModelItems) == 0 {
		defaults, ok := contracts.ConnectorDefaultExactModelNames(source.providerCode, source.capabilityDomain)
		if !ok {
			source.Push("账户 supportedModels 省略且 registry 没有 " + source.providerCode + " × " + source.capabilityDomain + " 的默认具体名：请显式提交 supportedModels")
			return nil
		}
		for _, name := range defaults {
			source.supportedModelItems = append(source.supportedModelItems, accountscore.SupportedModelInput{Model: name, MatchMode: accountscore.SupportMatchModeExact})
			source.supportedModels = append(source.supportedModels, name)
		}
	}
	if err := s.deps.ValidateSupportModelSet(source.supportedModelItems); err != nil {
		source.Push(err.Error())
		return nil
	}
	if source.healthCheckModel != "" {
		exactMember := false
		for _, item := range source.supportedModelItems {
			if item.MatchMode == accountscore.SupportMatchModeExact && item.Model == source.healthCheckModel {
				exactMember = true
				break
			}
		}
		if !exactMember {
			source.Push("账户 healthCheckModel 必须是 supportedModels 中 match_mode=exact 的支持项")
		}
	} else if planCtx.documentVersion >= 2 {
		derived := importDeriveHealthCheckModel(source.providerCode, source.capabilityDomain, source.supportedModelItems)
		if derived == "" {
			source.Push("账户 healthCheckModel 省略且无法派生：registry 默认具体名与 supportedModels 的 exact 交集为空")
		} else {
			source.healthCheckModel = derived
		}
	}
	// 映射校验（矩阵/遮蔽/目标支持项/自然键）：连接源一律取解析后的唯一
	// preset 允许集（端点形态自动派生，不读导入包声明）；解析失败时上面的
	// per-account message 已置 failed，此处跳过。
	if len(source.modelMappings) > 0 && source.connectionPreset != "" {
		modes := []string(nil)
		if !accountscore.EndpointModesDeclarationRetired(source.capabilityDomain) {
			modes = accountscore.AllowedEndpointModes(source.capabilityDomain, source.providerCode, source.connectionPreset)
		}
		if err := s.deps.ValidateModelMappings(source.modelMappings, source.supportedModelItems, source.capabilityDomain, modes); err != nil {
			source.Push(err.Error())
		}
	}
	return nil
}

// importDeriveHealthCheckModel 是导入链的检查模型缺省派生（§11.5）：registry
// 默认 exact 具体名 ∩ 集合 exact 项按 registry 顺序取首个命中，再退首个
// exact 项；集合无 exact 返回空串（调用方按账户级失败处理）。
func importDeriveHealthCheckModel(vendorCode, domain string, items []accountscore.SupportedModelInput) string {
	if names, ok := contracts.ConnectorDefaultExactModelNames(vendorCode, domain); ok {
		exactNames := map[string]bool{}
		for _, item := range items {
			if item.MatchMode == accountscore.SupportMatchModeExact {
				exactNames[item.Model] = true
			}
		}
		for _, name := range names {
			if exactNames[name] {
				return name
			}
		}
	}
	for _, item := range items {
		if item.MatchMode == accountscore.SupportMatchModeExact {
			return item.Model
		}
	}
	return ""
}

// resolveImportAccountGroup mirrors resolveAccountGroupAsync.
func (s *Service) resolveImportAccountGroup(ctx context.Context, plan *importAccountPlan, planCtx *importPlanContext,
	groupIDsByKey map[string]string, groupNamesToCreate map[string]ImportGroupCreatePlan,
) error {
	source := &plan.source
	item := &plan.item
	if source.groupID != "" && source.groupName != "" {
		item.Warnings = append(item.Warnings, "同时填写 groupId 和 groupName 时优先使用 groupId")
	}
	if source.groupID != "" {
		group, err := s.FindImportGroupByID(ctx, source.groupID, planCtx.access)
		if err != nil {
			return err
		}
		if group == nil {
			item.Messages = append(item.Messages, "分组不存在或无权使用："+source.groupID)
			return nil
		}
		// 组无 provider 维度（设计 §8）：分组供应商一致性校验随列退役，
		// groupId 归属与启用状态由 FindImportGroupByID 的作用域查询保证。
		plan.groupID = group.id
		return nil
	}
	if source.groupName == "" {
		item.Messages = append(item.Messages, "账户 groupId 或 groupName 必填")
		return nil
	}
	key := accountImportGroupKey(source.groupName)
	if existing, ok := groupIDsByKey[key]; ok {
		plan.groupID = existing
		return nil
	}
	group, err := s.findImportGroupOptionByName(ctx, source.groupName, planCtx)
	if err != nil {
		return err
	}
	if group != nil {
		groupIDsByKey[key] = group.id
		plan.groupID = group.id
		return nil
	}
	if !planCtx.createMissingGroups() {
		item.Messages = append(item.Messages, "分组不存在："+source.groupName)
		return nil
	}
	groupNamesToCreate[key] = ImportGroupCreatePlan{Name: source.groupName}
	return nil
}

// resolveImportAccountProxy mirrors resolveAccountProxyAsync（含代理池引用，
// 代理池设计 §8.4）：proxyRef/proxyProfileId 与 proxyPoolRef/proxyPoolId 互
// 斥；池只引用已存在且 enabled 的池，缺失/停用按账户级 message 明确失败，
// 不静默丢绑、不直连。proxyPoolRef 解析导出侧 "proxy-pool-<id>" 形态。
func (s *Service) resolveImportAccountProxy(ctx context.Context, plan *importAccountPlan, proxyByRef map[string]*importProxyPlan) error {
	source := &plan.source
	item := &plan.item
	hasProfileTarget := source.proxyRef != "" || source.proxyProfileID != ""
	hasPoolTarget := source.proxyPoolRef != "" || source.proxyPoolID != ""
	if hasProfileTarget && hasPoolTarget {
		item.Messages = append(item.Messages, "proxyRef/proxyProfileId 与 proxyPoolRef/proxyPoolId 只能填写一个")
		return nil
	}
	if source.proxyPoolRef != "" && source.proxyPoolID != "" {
		item.Messages = append(item.Messages, "proxyPoolRef 和 proxyPoolId 只能填写一个")
		return nil
	}
	if hasPoolTarget {
		requested := source.proxyPoolID
		if requested == "" {
			requested = importProxyPoolRefID(source.proxyPoolRef)
		}
		if requested == "" {
			item.Messages = append(item.Messages, "代理池引用无效："+source.proxyPoolRef)
			return nil
		}
		pool, err := s.FindImportPoolByID(ctx, requested)
		if err != nil {
			return err
		}
		if pool == nil {
			item.Messages = append(item.Messages, "代理池不存在："+requested)
			return nil
		}
		if !pool.enabled {
			item.Messages = append(item.Messages, "代理池已停用："+pool.name)
			return nil
		}
		plan.proxyPoolID = pool.id
		return nil
	}
	if source.proxyRef != "" && source.proxyProfileID != "" {
		item.Messages = append(item.Messages, "proxyRef 和 proxyProfileId 只能填写一个")
		return nil
	}
	if source.proxyProfileID != "" {
		proxy, err := s.FindImportProxyByID(ctx, source.proxyProfileID)
		if err != nil {
			return err
		}
		if proxy == nil {
			item.Messages = append(item.Messages, "代理不存在："+source.proxyProfileID)
			return nil
		}
		if !proxy.enabled {
			item.Messages = append(item.Messages, "代理已停用："+proxy.name)
			return nil
		}
		plan.proxyProfileID = proxy.id
		return nil
	}
	if source.proxyRef == "" {
		return nil
	}
	if planned, ok := proxyByRef[source.proxyRef]; ok {
		if planned.item.Action == ImportActionFailed {
			item.Messages = append(item.Messages, "代理引用不可用："+source.proxyRef)
		}
		if planned.item.Action == ImportActionSkip {
			item.Messages = append(item.Messages, "代理引用未创建："+source.proxyRef)
		}
		plan.proxyProfileID = planned.proxyProfileID
		return nil
	}
	proxy, err := s.FindImportProxyByID(ctx, source.proxyRef)
	if err != nil {
		return err
	}
	if proxy == nil {
		item.Messages = append(item.Messages, "代理引用不存在："+source.proxyRef)
		return nil
	}
	if !proxy.enabled {
		item.Messages = append(item.Messages, "代理已停用："+proxy.name)
		return nil
	}
	plan.proxyProfileID = proxy.id
	return nil
}

// GroupReference mirrors the facade write.go GroupReference row projection
// (findGroupSummary subset)；仅在本包 FindImportGroupByID → resolveImportAccountGroup
// 链内使用，不跨桥。
type GroupReference struct {
	id              string
	systemAccountID string
	name            sql.NullString
}

// FindImportGroupByID mirrors findGroupSummary for the slice subset: own-group
// visibility plus the unscoped admin view (resource authorizations are a
// companion slice).
func (s *Service) FindImportGroupByID(ctx context.Context, groupID string, access accountscore.AccessScope) (*GroupReference, error) {
	scoped := access.ManageableID()
	// 组无 provider 维度（设计 §8）：组身份只有 (system_account_id, name)。
	query := `SELECT id, system_account_id, name FROM ` + s.store.Table("groups") + ` WHERE id = ?`
	args := []any{groupID}
	if scoped != "" {
		query += ` AND system_account_id = ?`
		args = append(args, scoped)
	}
	query += ` LIMIT 1`
	var row GroupReference
	err := s.store.DB().QueryRowContext(ctx, s.store.Bind(query), args...).Scan(&row.id, &row.systemAccountID, &row.name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// findImportGroupOptionByName mirrors findGroupOptionByNameAsync: the
// manageable owner's groups, exact name match（组身份只有 (owner, name)）。
func (s *Service) findImportGroupOptionByName(ctx context.Context, name string, planCtx *importPlanContext) (*importGroupOption, error) {
	key := accountImportGroupKey(name)
	if planCtx != nil && planCtx.groupLookup != nil {
		if existing, ok := planCtx.groupLookup[key]; ok {
			return existing, nil
		}
	}
	normalized := strings.TrimSpace(name)
	owner := ""
	if planCtx != nil {
		owner = planCtx.targetOwner
	}
	var id string
	err := s.store.DB().QueryRowContext(ctx, s.store.Bind(`SELECT id FROM `+s.store.Table("groups")+`
		WHERE system_account_id = ? AND name = ?
		ORDER BY updated_at DESC, id ASC
		LIMIT 1`), owner, normalized).Scan(&id)
	var option *importGroupOption
	if err == nil {
		option = &importGroupOption{id: id, name: normalized}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if planCtx != nil {
		if planCtx.groupLookup == nil {
			planCtx.groupLookup = map[string]*importGroupOption{}
		}
		planCtx.groupLookup[key] = option
	}
	return option, nil
}

// accountImportGroupKey mirrors accountImportGroupKey：组身份只有名称
// （system_account_id 由 planCtx 统一限定）。
func accountImportGroupKey(name string) string {
	return strings.TrimSpace(name)
}

// markDuplicateImportItems mirrors markDuplicateAccountImportItems.
func markDuplicateImportItems(accounts []*importAccountPlan, skipDuplicates bool) {
	seenName := map[string]int{}
	for index := range accounts {
		plan := accounts[index]
		if plan.item.Action == ImportActionFailed {
			continue
		}
		nameKey := strings.TrimSpace(plan.source.name)
		if first, ok := seenName[nameKey]; ok {
			if skipDuplicates {
				plan.item.Action = ImportActionSkip
			} else {
				plan.item.Action = ImportActionFailed
			}
			plan.item.Messages = append(plan.item.Messages, fmt.Sprintf("与第 %d 条账户名称重复", first))
		} else {
			seenName[nameKey] = plan.source.index
		}
	}
}

// normalizeImportFamilyActions 把成员计划结果收敛到族级：族失败时全部成员
// 一律按失败呈现（不留下“族失败但成员仍可创建”的矛盾预览），成员任一非
// create 也让整族失败（2026-12-13 用户裁决：整族失败、其他族继续）。
func normalizeImportFamilyActions(families []importFamilyPlan) {
	for familyIndex := range families {
		family := &families[familyIndex]
		memberFailure := false
		for memberIndex := range family.members {
			if family.members[memberIndex].item.Action != ImportActionCreate {
				memberFailure = true
				break
			}
		}
		if memberFailure && family.item.Action == ImportActionCreate {
			family.item.Action = ImportActionFailed
			family.item.Messages = append(family.item.Messages, "子账户计划失败，整族不会导入")
		}
		if family.item.Action == ImportActionCreate {
			continue
		}
		for memberIndex := range family.members {
			member := &family.members[memberIndex]
			if member.item.Action == ImportActionCreate {
				member.item.Action = ImportActionFailed
				member.item.Messages = append(member.item.Messages, "所属族计划失败，子账户不会导入")
			}
		}
	}
}

// buildImportSummary mirrors buildAccountImportSummary.
func buildImportSummary(accounts []ImportItem, proxies []ImportProxyItem, groupsToCreate map[string]ImportGroupCreatePlan) ImportSummary {
	groupRefs := map[string]bool{}
	for _, item := range accounts {
		if item.Action == ImportActionFailed {
			continue
		}
		if item.GroupID != nil {
			groupRefs["id:"+*item.GroupID] = true
		} else if item.GroupName != nil {
			groupRefs[accountImportGroupKey(*item.GroupName)] = true
		}
	}
	summary := ImportSummary{
		Accounts: ImportAccountsSummary{Total: len(accounts)},
		Proxies:  ImportProxiesSummary{Total: len(proxies)},
		Groups:   ImportGroupsSummary{Create: len(groupsToCreate)},
	}
	for _, item := range accounts {
		switch item.Action {
		case ImportActionCreate:
			summary.Accounts.Create++
		case ImportActionSkip:
			summary.Accounts.Skip++
		case ImportActionFailed:
			summary.Accounts.Failed++
		}
	}
	for _, item := range proxies {
		switch item.Action {
		case ImportActionCreate:
			summary.Proxies.Create++
		case ImportActionReuse:
			summary.Proxies.Reuse++
		case ImportActionSkip:
			summary.Proxies.Skip++
		case ImportActionFailed:
			summary.Proxies.Failed++
		}
	}
	summary.Groups.Reuse = accountscore.MaxInt(0, len(groupRefs)-len(groupsToCreate))
	return summary
}

func renderImportAccountItems(accounts []importAccountPlan) []ImportItem {
	items := make([]ImportItem, 0, len(accounts))
	for index := range accounts {
		items = append(items, accounts[index].item)
	}
	return items
}

func renderImportProxyItems(proxies []importProxyPlan) []ImportProxyItem {
	items := make([]ImportProxyItem, 0, len(proxies))
	for index := range proxies {
		items = append(items, proxies[index].item)
	}
	return items
}

func TextPointerOrNil(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// ---- execution (account-import-executor.ts + resource/account creators) ----

func (s *Service) executeImportPlan(ctx context.Context, plan *ImportPlan, access accountscore.AccessScope) error {
	now := s.store.Now()
	nowISO := accountscore.IsoMillis(now)
	owner, err := access.OwnerID()
	if err != nil {
		return err
	}

	// 1. Proxies: create planned rows, reuse on duplicate names, map refs.
	createdProxyByRef := map[string]string{}
	for index := range plan.proxies {
		proxy := &plan.proxies[index]
		if proxy.item.Action == ImportActionReuse && proxy.proxyProfileID != "" {
			createdProxyByRef[proxy.source.ref] = proxy.proxyProfileID
			continue
		}
		if proxy.item.Action != ImportActionCreate {
			continue
		}
		proxyID, reuse, err := s.createImportProxy(ctx, proxy, owner, nowISO)
		if err != nil {
			proxy.item.Action = ImportActionFailed
			proxy.item.Messages = []string{err.Error()}
			plan.result.Summary.Proxies.Create--
			plan.result.Summary.Proxies.Failed++
			continue
		}
		proxy.proxyProfileID = proxyID
		proxy.item.ProxyProfileID = &proxyID
		if reuse {
			proxy.item.Action = ImportActionReuse
			proxy.item.Messages = []string{"代理名称已存在，已复用现有代理"}
			plan.result.Summary.Proxies.Create--
			plan.result.Summary.Proxies.Reuse++
		} else {
			proxy.item.Messages = []string{"已创建代理"}
		}
		createdProxyByRef[proxy.source.ref] = proxyID
	}

	// 2. Proxy refs created during this run resolve onto their accounts
	//（族成员同样消费族级 proxyRef，必须一起解析）。
	allPlans := importPlanAccountPointers(plan)
	for _, account := range allPlans {
		if account.item.Action != ImportActionCreate || account.source.proxyRef == "" || account.proxyProfileID != "" {
			continue
		}
		if proxyID, ok := createdProxyByRef[account.source.proxyRef]; ok {
			account.proxyProfileID = proxyID
		}
	}

	// 3. Accounts whose proxy failed to create fail before any write
	// (failAccountsWithUnresolvedImportProxy).
	proxyPlanByRef := map[string]bool{}
	for index := range plan.proxies {
		proxyPlanByRef[plan.proxies[index].source.ref] = true
	}
	for _, account := range allPlans {
		if account.item.Action != ImportActionCreate || account.source.proxyRef == "" || account.proxyProfileID != "" {
			continue
		}
		if !proxyPlanByRef[account.source.proxyRef] {
			continue
		}
		account.item.Action = ImportActionFailed
		account.item.Messages = []string{"代理创建失败，账户未导入：" + account.source.proxyRef}
		plan.result.Summary.Accounts.Create--
		plan.result.Summary.Accounts.Failed++
	}

	// 4. Groups: create planned rows, reuse on duplicate names.
	for key, group := range plan.groupNamesToCreate {
		groupID, reuse, err := s.CreateImportGroup(ctx, group, owner, nowISO)
		if err != nil {
			if reuse {
				plan.groupIDsByKey[key] = groupID
				plan.result.Summary.Groups.Create--
				plan.result.Summary.Groups.Reuse++
				continue
			}
			plan.result.Summary.Groups.Create--
			plan.result.Summary.Groups.Failed++
			for _, account := range allPlans {
				if account.source.groupName != "" &&
					accountImportGroupKey(account.source.groupName) == key &&
					account.item.Action == ImportActionCreate {
					account.item.Action = ImportActionFailed
					account.item.Messages = []string{err.Error()}
					plan.result.Summary.Accounts.Create--
					plan.result.Summary.Accounts.Failed++
				}
			}
			continue
		}
		plan.groupIDsByKey[key] = groupID
	}

	// 5. Accounts: create through the shared create path.
	for index := range plan.accounts {
		account := &plan.accounts[index]
		if account.item.Action != ImportActionCreate {
			continue
		}
		groupID := account.groupID
		if groupID == "" && account.source.groupName != "" {
			groupID = plan.groupIDsByKey[accountImportGroupKey(account.source.groupName)]
		}
		input := ImportCreateInput(&account.source, groupID, account.proxyProfileID, account.proxyPoolID)
		createdID, createdStatus, err := s.deps.Writer.CreateAccount(ctx, input, access)
		if err != nil {
			// 重名分类（BUG-0294/A15）：Create 已把原始 UNIQUE 冲突预转为
			// *accountscore.ConflictError（write.go 的 duplicateAccountNameError），
			// 执行层除保留原始 UNIQUE 文本分类外，还须识别该预转结果，
			// skipDuplicates 的 skip 臂才可达（Node 契约：开启时重名记 skip）。
			// CreateAccount 路径上的 ConflictError 只可能是账户重名——代理/分组
			// 重名的 ConflictError 由本文件各自的创建臂产生，不经过这里。
			var nameConflict *accountscore.ConflictError
			if (accountscore.DuplicateAccountNameError(err, account.source.name) != nil || errors.As(err, &nameConflict)) && PlanSkipDuplicates(plan) {
				account.item.Action = ImportActionSkip
				account.item.Messages = []string{err.Error()}
				plan.result.Summary.Accounts.Create--
				plan.result.Summary.Accounts.Skip++
				continue
			}
			account.item.Action = ImportActionFailed
			account.item.Messages = []string{err.Error()}
			plan.result.Summary.Accounts.Create--
			plan.result.Summary.Accounts.Failed++
			continue
		}
		account.item.AccountID = &createdID
		if createdStatus == "pending_test" {
			// 媒体域账户无后台激活检查途径，pending_test 不会自动转可调度：
			// 成功文案按计划条目回显域分流，避免「等待后台健康检查」误导。
			if domain := account.item.CapabilityDomain; domain != nil && (*domain == "video" || *domain == "audio" || *domain == "image") {
				account.item.Messages = []string{"已创建账户，媒体账户无后台激活检查，请手动启用"}
			} else {
				account.item.Messages = []string{"已创建账户，等待后台健康检查通过后参与调度"}
			}
		} else {
			account.item.Messages = []string{"已创建账户"}
		}
	}

	// 6. Families: parent + members in one transaction; conflict/error rolls
	// back the whole family and continues with the next one.
	s.executeImportFamilyPlan(ctx, plan, access)

	plan.result.Accounts = renderImportAccountItems(plan.accounts)
	plan.result.Families = renderImportFamilyItems(plan.families)
	plan.result.Proxies = renderImportProxyItems(plan.proxies)
	recountImportPlanSummary(plan)
	plan.result.Imported = true
	plan.result.CanImport = false
	return nil
}

// importPlanAccountPointers 汇总独立账户与族成员的指针，供代理解析/分组
// 失败等执行前阶段统一处理。
func importPlanAccountPointers(plan *ImportPlan) []*importAccountPlan {
	accounts := make([]*importAccountPlan, 0, len(plan.accounts))
	for index := range plan.accounts {
		accounts = append(accounts, &plan.accounts[index])
	}
	for familyIndex := range plan.families {
		for memberIndex := range plan.families[familyIndex].members {
			accounts = append(accounts, &plan.families[familyIndex].members[memberIndex])
		}
	}
	return accounts
}

// PlanSkipDuplicates mirrors PlanSkipDuplicates (facade tests call it directly).
func PlanSkipDuplicates(plan *ImportPlan) bool {
	_, _, duplicates := plan.Options.resolve()
	return duplicates
}

// createImportProxy mirrors createPlannedImportProxies' create branch: the
// insert, with the duplicate-name reuse fallback signaled through reuse.
func (s *Service) createImportProxy(ctx context.Context, proxy *importProxyPlan, ownerID, nowISO string) (string, bool, error) {
	proxyID := s.deps.NewResourceID("proxy")
	var sealedPassword sql.NullString
	if proxy.source.password != "" {
		sealed, err := accountscore.EncryptJSON(s.store.Secret(), accountscore.Credentials{"password": proxy.source.password})
		if err != nil {
			return "", false, err
		}
		sealedPassword = sql.NullString{String: sealed, Valid: true}
	}
	nullableText := func(value string) sql.NullString {
		if value == "" {
			return sql.NullString{}
		}
		return sql.NullString{String: value, Valid: true}
	}
	_, err := s.store.DB().ExecContext(ctx, s.store.Bind(`INSERT INTO `+s.store.Table("proxy_profiles")+`
		(id, system_account_id, name, description, type, host, port, username, password_encrypted,
		 enabled, test_status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'unknown', ?, ?)`),
		proxyID, ownerID, proxy.source.name, nullableText(proxy.source.description),
		proxy.source.proxyType, proxy.source.host, proxy.source.port,
		nullableText(proxy.source.username), sealedPassword,
		// proxy_profiles.enabled 在 PG 为 boolean，直接绑 bool（BoolInt 的
		// 0/1 整数在 PG 驱动下无法写入 boolean 列）。
		proxy.source.enabled, nowISO, nowISO)
	if err == nil {
		return proxyID, false, nil
	}
	if duplicate := DuplicateProxyNameError(err, proxy.source.name); duplicate != nil {
		existing := s.findImportProxyOptionByName(ctx, proxy.source.name, nil)
		if existing != nil {
			return existing.id, true, nil
		}
		return "", false, duplicate
	}
	return "", false, err
}

// CreateImportGroup mirrors createPlannedImportGroups' create branch: the
// insert, with the duplicate-name reuse fallback signaled through reuse.
func (s *Service) CreateImportGroup(ctx context.Context, group ImportGroupCreatePlan, ownerID, nowISO string) (string, bool, error) {
	groupID := s.deps.NewResourceID("grp")
	_, err := s.store.DB().ExecContext(ctx, s.store.Bind(`INSERT INTO `+s.store.Table("groups")+`
		(id, system_account_id, name, description, enabled, is_default, group_type,
		 scheduling_policy_json, created_at, updated_at)
		VALUES (?, ?, ?, '由账户导入自动创建', 1, 0, 'personal', NULL, ?, ?)`),
		groupID, ownerID, group.Name, nowISO, nowISO)
	if err == nil {
		return groupID, false, nil
	}
	if duplicate := DuplicateImportGroupNameError(err, group.Name); duplicate != nil {
		existing, lookupErr := s.findImportGroupOptionByName(ctx, group.Name, nil)
		if lookupErr == nil && existing != nil {
			return existing.id, true, nil
		}
		return "", false, duplicate
	}
	return "", false, err
}

// ImportCreateInput mirrors buildAccountImportCreatePayload + the create
// status remap (active imports start as pending_test for the initial health
// check). proxyPoolID 是已解析的池绑定（代理池设计 §8.4，空串 = 无池绑定）；
// 创建事务按池策略分配粘性租约（reason=initial）。
func ImportCreateInput(source *NormalizedImportAccount, groupID, proxyProfileID, proxyPoolID string) accountscore.CreateInput {
	input := accountscore.CreateInput{
		ProviderCode:   source.providerCode,
		Name:           source.name,
		ProtocolFamily: source.protocolFamily,
		BaseURL:        source.baseURL,
		Credentials:    source.credentials,
		// v27（设计 §11.5）：支持项走对象载体（名字 + matchMode）进创建链的
		// buildSupportModelSet；字符串载体仅作程序化兜底，两者不同时提交。
		SupportedModelItems: source.supportedModelItems,
		ModelMappings:       source.modelMappings,
		Tags:                source.tags,
	}
	// v4 协议随创建负载落列（chat 行已校验必填且属于 preset 声明面，五域行
	// 为域名），执行链经 Store.Create 重验（不信任预览结果）。
	if source.protocolFace != "" {
		face := source.protocolFace
		input.ProtocolFace = &face
	}
	// 去供应商化加法字段：多协议通用账户把 protocols/testProtocol 原样交给
	// Store.Create（连接集合与站点根派生在写面完成）。
	if len(source.protocols) > 0 {
		input.Protocols = append([]string{}, source.protocols...)
	}
	if source.testProtocol != "" {
		testProtocol := source.testProtocol
		input.TestProtocol = &testProtocol
	}
	// M2 导入严格校验：包内推导域随创建负载落列，执行链经 Store.Create 对
	// ⊆ allowed 重验（不信任预览结果）。
	input.CapabilityDomain = source.capabilityDomain
	if source.temporaryUnavailableContinuousProbeEnabled != nil {
		input.TemporaryUnavailableContinuousProbeEnabled = source.temporaryUnavailableContinuousProbeEnabled
	}
	if source.backgroundProbeEnabled != nil && !*source.backgroundProbeEnabled {
		// 手动模式导入（总开关设计 §8）：开关随负载落列；状态不 remap——
		// active 保持 active（显式提交即账户所有者选择，凭据安全门已由缺省
		// 停用承载），pending_test 已在计划层拒绝，error 兼容程序化适配器，
		// 其余落停用。
		input.BackgroundProbeEnabled = source.backgroundProbeEnabled
		switch source.status {
		case "active":
			input.Status = accountscore.CreationStatus{Status: "active", SkipInitialHealthCheck: true, Schedulable: true}
		case "error":
			input.Status = accountscore.CreationStatus{Status: "error", Schedulable: false}
		default:
			input.Status = accountscore.CreationStatus{Status: "disabled", Schedulable: false}
		}
	} else {
		status := source.status
		if status == "active" {
			status = "pending_test"
		}
		input.Status = accountscore.AccountCreationStatusInput(status)
		input.PreservePendingTest = input.Status.Status == "pending_test"
	}
	if source.concurrencyLimit > 0 {
		limit := source.concurrencyLimit
		input.ConcurrencyLimit = &limit
	}
	// 每分钟请求上限（设计 §6.4）：键存在且 >=0 时随创建负载落列（0 = 不限制），
	// 键缺失（-1 哨兵）不写指针，Store.Create 缺省落 0。
	if source.rpmLimit >= 0 {
		limit := source.rpmLimit
		input.RPMLimit = &limit
	}
	if source.priority >= 0 {
		priority := source.priority
		input.Priority = &priority
	}
	if source.superPriorityEnabled != nil {
		input.SuperPriorityEnabled = source.superPriorityEnabled
	}
	if source.fallbackEnabled != nil {
		input.FallbackEnabled = source.fallbackEnabled
	}
	if source.healthCheckModel != "" {
		text := source.healthCheckModel
		input.HealthCheckModel = &text
	}
	if groupID != "" {
		input.GroupID = &groupID
	}
	if proxyProfileID != "" {
		input.ProxyProfileID = &proxyProfileID
	}
	if proxyPoolID != "" {
		input.ProxyPoolID = &proxyPoolID
	}
	if source.accountExpiresAt != "" {
		text := source.accountExpiresAt
		input.AccountExpiresAt = &text
	}
	input.AvailabilitySchedule = source.availabilityScheduleRaw
	if source.notes != "" {
		text := source.notes
		input.Notes = &text
	}
	return input
}

// DuplicateProxyNameError mirrors isDuplicateProxyNameError.
// W29-②：生产 PG 臂按 SQLSTATE 23505 + 唯一索引名识别（生产 DDL 为
// maintenance/internal/schema/pg_schema_business_indexes.go 的
// `CREATE UNIQUE INDEX idx_proxy_profiles_name_unique ON proxy_profiles(name)`）；
// 既有 `UNIQUE constraint failed` 文本臂保留为同一冲突的文本形态匹配。
func DuplicateProxyNameError(err error, name string) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "idx_proxy_profiles_name_unique" {
		return &accountscore.ConflictError{Message: "代理名称已存在：" + name}
	}
	message := err.Error()
	if strings.Contains(message, "UNIQUE constraint failed") && strings.Contains(message, "proxy_profiles") && strings.Contains(message, "name") {
		return &accountscore.ConflictError{Message: "代理名称已存在：" + name}
	}
	return nil
}

// DuplicateImportGroupNameError mirrors isDuplicateGroupNameError.
func DuplicateImportGroupNameError(err error, name string) error {
	if err == nil {
		return nil
	}
	message := err.Error()
	// 组无 provider 维度（设计 §8）：唯一身份是 binary (system_account_id,
	// name)，索引名 idx_groups_owner_name_unique；旧 provider 三元唯一索引
	// 随列退役，不再匹配。
	if strings.Contains(message, "idx_groups_owner_name_unique") ||
		strings.Contains(message, "UNIQUE constraint failed: groups.system_account_id, groups.name") ||
		strings.Contains(message, "UNIQUE constraint failed: juhe_business.groups.system_account_id, juhe_business.groups.name") {
		return &accountscore.ConflictError{Message: "分组名称已存在：" + name}
	}
	return nil
}
