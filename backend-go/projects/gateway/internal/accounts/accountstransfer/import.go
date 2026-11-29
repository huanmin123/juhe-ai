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
}

// ImportItem mirrors AccountImportItem.
type ImportItem struct {
	Index                     int     `json:"index"`
	Ref                       *string `json:"ref,omitempty"`
	Name                      *string `json:"name,omitempty"`
	ProviderCode              *string `json:"providerCode,omitempty"`
	ProviderProtocolProfileID *string `json:"providerProtocolProfileId,omitempty"`
	ProtocolCode              *string `json:"protocolCode,omitempty"`
	ProtocolVersion           *string `json:"protocolVersion,omitempty"`
	AccountType               *string `json:"accountType,omitempty"`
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
	// preset 是该档案在 registry 中唯一对应的 connection preset（T254），
	// 供导入校验 connections 与档案同源。
	preset       string
	accountTypes []string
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

// importAccountTypesForPreset 从 registry 连接组合表派生该 vendor + preset
// 允许的账户类型集合（api_key / oauth / google_oauth）。按 combo.Vendor 匹配
// （与探针 probeProfileVendor 同口径）。空集合表示档案不属于该 vendor，由调用方
// fail closed。
func importAccountTypesForPreset(vendorCode, preset string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, combo := range contracts.AllowedConnectorCombos() {
		if combo.Vendor != vendorCode || combo.Preset != preset {
			continue
		}
		if seen[combo.AccountType] {
			continue
		}
		seen[combo.AccountType] = true
		out = append(out, combo.AccountType)
	}
	return out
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
	accountTypes := importAccountTypesForPreset(provider.code, preset)
	if len(accountTypes) == 0 {
		return nil
	}
	return &importProviderProfile{
		id: requested, providerCode: provider.code, name: requested,
		enabled:      provider.enabled,
		protocolCode: protocolCode, protocolVersion: protocolVersion,
		preset:       preset,
		accountTypes: accountTypes,
	}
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
	// 目标 schema（§9.1/§9.3）只注册九家真实厂商：不再合成 "openai" 兼容条目。
	// 非原生来源由适配器按模型名推断厂商后写入真实 providerCode；原生导入文档
	// 携带 openai/hybrid 词根时按「不支持的供应商」拒绝，不静默落通用连接器。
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
	index                     int
	ref                       string
	name                      string
	providerCode              string
	providerProtocolProfileID string
	protocolCode              string
	protocolVersion           string
	accountType               string
	status                    string
	credentials               accountscore.Credentials
	groupID                   string
	groupName                 string
	proxyRef                  string
	proxyProfileID            string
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
	healthCheckEndpointMode string
	modelMappings           []accountscore.ModelMapping
	tags                    []string
	accountExpiresAt        string
	availabilityScheduleRaw any
	notes                   string
	// capabilityDomain 是包内账户的推导域（M2 导入严格校验）：随创建负载
	// 写入 accounts.capability_domain，执行链经 Store.Create 重验 ⊆ allowed。
	capabilityDomain string

	// connections / healthCheckConnectionPresetCode 是 §8 wire schema 的连接
	// 集合与健康检查连接维度入参（B1 断点批）：载荷携带则随 ImportCreateInput
	// 进 Store.Create 全流程落库；旧格式缺省按 per-account message 显式失败，
	// 不造兼容层。
	connections                     []accountscore.ConnectionInput
	healthCheckConnectionPresetCode string

	// backgroundProbeEnabled 是导入包的后台自动探测总开关（总开关设计 §8）：
	// nil = 未提交（缺省开启，行为零变化）；显式关闭落手动模式导入语义。
	backgroundProbeEnabled *bool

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
	rawAccounts, rawProxies, documentVersion, ok := validateImportRoot(adaptedData, &validationMessages)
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
	for index, raw := range rawAccounts {
		plan, err := s.planImportAccount(ctx, raw, index+1, planCtx, proxyByRef, groupIDsByKey, groupNamesToCreate)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, plan)
	}
	markDuplicateImportItems(accounts, planCtx.skipDuplicates())

	result.Proxies = renderImportProxyItems(proxyPlans)
	result.Accounts = renderImportAccountItems(accounts)
	result.Summary = buildImportSummary(result.Accounts, result.Proxies, groupNamesToCreate)
	result.CanImport = result.Summary.Accounts.Failed == 0 &&
		result.Summary.Proxies.Failed == 0 &&
		result.Summary.Accounts.Create > 0

	return &ImportPlan{
		result: result, accounts: accounts, proxies: proxyPlans,
		groupIDsByKey: groupIDsByKey, groupNamesToCreate: groupNamesToCreate,
		Options: rawOptions,
	}, nil
}

// ---- root validation (account-import-root-validation.ts) ----

// importRootKeys 增加顶层 proxyPools（代理池设计 §8.4 导入协议）：第一版只读
// 引用，不创建池；目标环境缺失/停用池时按账户级失败明确拒绝（不静默丢绑、
// 不直连）。
var importRootKeys = map[string]bool{"type": true, "version": true, "proxies": true, "proxyPools": true, "accounts": true}

// validateImportRoot 校验导入文档根形状并解析协议版本。v2（自定义模型与模型
// 映射设计 §11.5，AI账户导入协议）：supportedModels 为 {model, matchMode}
// 对象数组；v1（旧导出文件与适配器合成文档）：字符串数组逐项 exact。旧二进制
// 拒绝 v2 不在本仓范围，不做运行时双读之外的反向兼容。
func validateImportRoot(data any, messages *[]string) (rawAccounts, rawProxies []any, documentVersion int, ok bool) {
	record, isRecord := data.(map[string]any)
	if !isRecord {
		*messages = append(*messages, "导入内容必须是 JSON 对象")
		return nil, nil, 0, false
	}
	appendUnknownImportFields(record, importRootKeys, "导入内容", messages)
	if text, isText := record["type"].(string); !isText || text != AccountImportProtocolType {
		*messages = append(*messages, "type 必须是 "+AccountImportProtocolType)
	}
	version := 0
	if rawVersion, isNumber := record["version"].(float64); isNumber {
		if candidate := int(rawVersion); candidate == 1 || candidate == AccountImportProtocolVersion {
			version = candidate
		}
	}
	if version == 0 {
		*messages = append(*messages, fmt.Sprintf("version 必须是 1 或 %d", AccountImportProtocolVersion))
	}
	if len(*messages) > 0 {
		return nil, nil, 0, false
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
	if len(*messages) > 0 {
		return nil, nil, 0, false
	}
	if len(rawAccounts) == 0 {
		*messages = append(*messages, "accounts 至少需要 1 条账户")
		return nil, nil, 0, false
	}
	if len(rawAccounts) > MaxImportedAccounts {
		*messages = append(*messages, fmt.Sprintf("accounts 单次最多导入 %d 条", MaxImportedAccounts))
		return nil, nil, 0, false
	}
	if len(rawProxies) > MaxImportedProxies {
		*messages = append(*messages, fmt.Sprintf("proxies 单次最多导入 %d 条", MaxImportedProxies))
		return nil, nil, 0, false
	}
	return rawAccounts, rawProxies, version, true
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

// ImportConnectionsField 解析导入包账户的 connections 数组（§8 wire schema）：
// 缺省/非数组返回 nil（由调用方按「旧格式无 connections」显式失败），元素
// 经共享 accountscore.ParseConnectionInput 严格解析（未知键/缺失必填键报
// message），不造兼容层。
func ImportConnectionsField(record map[string]any, key, label string, messages *[]string) []accountscore.ConnectionInput {
	value, exists := record[key]
	if !exists || value == nil {
		return nil
	}
	list, ok := value.([]any)
	if !ok {
		*messages = append(*messages, label+"必须是连接对象数组")
		return nil
	}
	output := []accountscore.ConnectionInput{}
	for _, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			*messages = append(*messages, label+"条目必须是对象")
			return nil
		}
		connection, ok := accountscore.ParseConnectionInput(entry)
		if !ok {
			*messages = append(*messages, label+"条目必须包含 connectionPresetCode、baseUrl、非空 endpointModes 和显式 enabled")
			return nil
		}
		output = append(output, connection)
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
	"ref": true, "name": true, "providerCode": true, "providerProtocolProfileId": true,
	"type": true, "status": true, "credentials": true, "groupId": true, "groupName": true,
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
	source.accountType = "api_key"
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
	source.providerProtocolProfileID = ImportOptionalTextField(record, "providerProtocolProfileId", "账户 providerProtocolProfileId", messages)
	if source.providerCode == "" {
		source.Push("账户 providerCode 不能为空")
	}
	if typeInput := ImportOptionalTextField(record, "type", "账户 type", messages); typeInput != "" {
		source.accountType = typeInput
	} else {
		source.Push("账户 type 不能为空")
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
	source.healthCheckEndpointMode = ImportOptionalHealthCheckEndpointModeField(record, "healthCheckEndpointMode", "账户 healthCheckEndpointMode", messages)
	// Parsed for validation parity only; the column default owns the effective
	// value in this slice.
	ImportOptionalBooleanField(record, "temporaryUnavailableContinuousProbeEnabled", "账户 temporaryUnavailableContinuousProbeEnabled", messages)
	// 后台自动探测总开关（总开关设计 §8 导入语义）：显式关闭落手动模式——
	// 缺省状态改停用（保留「凭据未验证」安全门，预览消息提示手动启用），显式
	// 状态仅允许 active / error / disabled，不产生 pending_test。
	source.backgroundProbeEnabled = ImportOptionalBooleanField(record, "backgroundProbeEnabled", "账户 backgroundProbeEnabled", messages)
	source.modelMappings = ImportModelMappingsField(record, "modelMappings", "账户 modelMappings", messages, planCtx.documentVersion)
	// B1 断点批（设计 §8）：connections 元素契约与管理面同款（共享
	// accountscore.ParseConnectionInput）；健康检查三件套缺失的显式失败在
	// supportedModels 终值化之后统一裁定（见 planImportAccount 尾段）。
	source.connections = ImportConnectionsField(record, "connections", "账户 connections", messages)
	source.healthCheckConnectionPresetCode = ImportOptionalTextField(record, "healthCheckConnectionPresetCode", "账户 healthCheckConnectionPresetCode", messages)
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

	applyImportAccountProtocolProfileDefaults(source, planCtx.providers)

	plan.item.Ref = TextPointerOrNil(source.ref)
	plan.item.Name = TextPointerOrNil(source.name)
	plan.item.ProviderCode = TextPointerOrNil(source.providerCode)
	plan.item.GroupName = TextPointerOrNil(source.groupName)
	plan.item.GroupID = TextPointerOrNil(source.groupID)
	plan.item.ProxyRef = TextPointerOrNil(source.proxyRef)
	plan.item.ProxyPoolRef = TextPointerOrNil(source.proxyPoolRef)

	validateImportProviderAndBasics(source, planCtx.providers)
	plan.item.ProviderProtocolProfileID = TextPointerOrNil(source.providerProtocolProfileID)
	plan.item.ProtocolCode = TextPointerOrNil(source.protocolCode)
	plan.item.ProtocolVersion = TextPointerOrNil(source.protocolVersion)
	plan.item.AccountType = TextPointerOrNil(source.accountType)

	// M2 导入严格校验（计划 §服务端统一校验）：包内账户用共享包
	// ParseEndpointModes + DeriveDomain 推导域并在预览条目回显；modes 缺省
	// 按推导域默认集补齐（同创建第 2 条规则）；声明无法推导的形态（空/null/
	// 非数组/未知值）不猜域，由既有凭据归一化错误报失败。
	applyImportCapabilityDomain(source, planCtx.providers)
	plan.item.CapabilityDomain = TextPointerOrNil(source.capabilityDomain)

	// Credential normalization (account-import-account-plan.ts:257-277): the
	// normalized record feeds Store.Create; a failure lands as a per-account
	// message and marks the item failed, exactly like the Node plan helper.
	s.normalizeImportAccountCredentials(source)

	// M2 导入严格校验（续）：归一化后的最终声明集必须 ⊆ 推导域允许集
	//（含混合能力包）——冲突以 per-account message 呈现并置 failed
	//（CanImport=false），不静默裁剪；预览与执行共用本计划函数，执行链经
	// Store.Create 重验。
	assertImportCapabilityDomainBounds(source, planCtx.providers)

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
	// B1 断点批（设计 §8 wire schema）：连接集合与健康检查三件套缺省按
	// per-account message 显式失败（旧格式导入包报错清单，不造兼容层）。
	// 非原生来源（sub2api/cpa/channel 等适配器合成）按适配器契约在
	// supportedModels 终值化后补齐健康检查模型维度——适配器不读库，无法预知
	// 供应商默认支持模型；连接 preset 与检查形态由适配器写入。
	if planCtx.sourceMode != ImportSourceNative && len(source.connections) > 0 {
		if source.healthCheckModel == "" && len(source.supportedModels) > 0 {
			source.healthCheckModel = source.supportedModels[0]
		}
		if source.healthCheckConnectionPresetCode == "" {
			source.healthCheckConnectionPresetCode = source.connections[0].ConnectionPresetCode
		}
		if source.healthCheckEndpointMode == "" {
			// 检查形态缺省流式优先（AI账户检查模型与人工测试设计 2026-10-19
			// 定案）：先取首个可检查 _sse 形态，再退回连接声明顺序首个可检查
			// 形态。适配器合成的连接已按 _sse 在前排列，此分支兜住上游包内
			// endpointModes 顺序不规范的来源。
			for _, mode := range source.connections[0].EndpointModes {
				if accountscore.AccountHealthCheckEndpointModes[mode] && strings.HasSuffix(mode, "_sse") {
					source.healthCheckEndpointMode = mode
					break
				}
			}
			if source.healthCheckEndpointMode == "" {
				for _, mode := range source.connections[0].EndpointModes {
					if accountscore.AccountHealthCheckEndpointModes[mode] {
						source.healthCheckEndpointMode = mode
						break
					}
				}
			}
		}
	}
	if len(source.connections) == 0 {
		source.Push("账户 connections 不能为空：导入包必须显式提交非空 connections 数组（connectionPresetCode/baseUrl/endpointModes/enabled）")
	}
	if len(source.connections) > 1 {
		source.Push("账户 connections 必须恰好一条：账户只支持一个上游连接（一个 Base URL）；多个 API Key 请在 credentials 中配置，不支持多连接")
	}
	if source.healthCheckConnectionPresetCode == "" {
		source.Push("账户 healthCheckConnectionPresetCode 不能为空：健康检查三件套必须显式提交")
	}
	if source.healthCheckModel == "" {
		source.Push("账户 healthCheckModel 不能为空：健康检查三件套必须显式提交")
	}
	if source.healthCheckEndpointMode == "" {
		source.Push("账户 healthCheckEndpointMode 不能为空：健康检查三件套必须显式提交")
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

// applyImportAccountProtocolProfileDefaults mirrors
// applyImportAccountProtocolProfileDefaults: the requested profile is resolved
// against the provider and the protocol columns are pinned.
func applyImportAccountProtocolProfileDefaults(source *NormalizedImportAccount, providers map[string]*ImportProvider) {
	provider := providers[source.providerCode]
	if provider == nil {
		return
	}
	requestedProfileID := strings.TrimSpace(source.providerProtocolProfileID)
	if requestedProfileID == "" {
		source.Push("账户 providerProtocolProfileId 不能为空")
		return
	}
	profile := importProviderProfileFor(provider, requestedProfileID)
	if profile == nil || profile.providerCode != source.providerCode {
		return
	}
	source.providerProtocolProfileID = profile.id
	source.protocolCode = profile.protocolCode
	source.protocolVersion = profile.protocolVersion
	// 档案是唯一入口（导入协议 §2）：preset↔profile 在 registry 一一对应，
	// 显式 connections 与健康检查连接必须与档案同 preset，避免「提交 general
	// 档案、落 coding 连接」的静默身份错配。
	for index, connection := range source.connections {
		if connection.ConnectionPresetCode != profile.preset {
			source.Push(fmt.Sprintf("账户 connections[%d].connectionPresetCode=%s 与 providerProtocolProfileId=%s 的 preset=%s 不一致",
				index, connection.ConnectionPresetCode, profile.id, profile.preset))
		}
	}
	if source.healthCheckConnectionPresetCode != "" && source.healthCheckConnectionPresetCode != profile.preset {
		source.Push(fmt.Sprintf("账户 healthCheckConnectionPresetCode=%s 与 providerProtocolProfileId=%s 的 preset=%s 不一致",
			source.healthCheckConnectionPresetCode, profile.id, profile.preset))
	}
}

// normalizeImportAccountCredentials mirrors the credential normalization block
// of account-import-account-plan.ts: normalize the raw credentials with the
// resolved provider profile context, push the failure as a per-account message
// and keep the raw record untouched (Store.Create re-normalizes for the write).
func (s *Service) normalizeImportAccountCredentials(source *NormalizedImportAccount) {
	clientCompatibility, err := s.deps.NormalizeOpenAIAccountClientCompatibility(
		source.providerCode,
		source.accountType,
		"",
		accountscore.ProtocolPredicate{
			ProviderCode:              source.providerCode,
			ProtocolCode:              source.protocolCode,
			ProtocolVersion:           source.protocolVersion,
			ProviderProtocolProfileID: source.providerProtocolProfileID,
		},
	)
	if err != nil {
		source.Push(err.Error())
		return
	}
	normalized, err := s.deps.NormalizeCredentialsForWrite(source.accountType, source.credentials, &accountscore.EndpointModeDefaultContext{
		ProviderCode:              source.providerCode,
		AccountType:               source.accountType,
		ClientCompatibility:       clientCompatibility,
		ProviderProtocolProfileID: source.providerProtocolProfileID,
		ProtocolCode:              source.protocolCode,
		ProtocolVersion:           source.protocolVersion,
		// 推导域（applyImportCapabilityDomain 已按五域退役口径剥离凭据键）：
		// 五域不播种默认集、不落 supported_endpoint_modes；chat 缺省语义不变。
		CapabilityDomain: source.capabilityDomain,
	})
	if err != nil {
		source.Push(err.Error())
		return
	}
	source.credentials = normalized
}

// applyImportCapabilityDomain 是 M2 导入严格校验的第一段：解析包内凭据的
// supported_endpoint_modes 声明（共享包 ParseEndpointModes），ModesOK 用
// DeriveDomain 推导域、缺失视为 chat；modes 缺省（键不存在）时按推导域默认
// 集补齐（DefaultEndpointModesForDomain，空集 = 该供应商不支持该域，直接报
// 失败）。声明存在但无法证明与运行时口径一致（空数组/null/非数组/未知值）
// 时不推导、不回显，交给既有凭据归一化错误路径（六态分类不动，既有失败清单
// 语义沿用）。
// 2026-11-21 五域退役（AI账户上游接口能力设计 §3.3）：包内 modes 仅用于推域
// （历史导入文件兼容）——推导域为五域时落库剥离凭据键、不补缺省、不做 ⊆
// allowed 校验（见 assertImportCapabilityDomainBounds 分路）；chat 导入校验保留。
func applyImportCapabilityDomain(source *NormalizedImportAccount, providers map[string]*ImportProvider) {
	if !importCapabilityContextResolvable(source, providers) {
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
	if accountscore.EndpointModesDeclarationRetired(string(derived)) {
		// 五域声明面退役：modes 仅用于推域，落库剥离凭据键（历史/混合输入一并
		// 清理；后续 normalizeImportAccountCredentials 按域上下文剥键且不播种）。
		stripped := accountscore.Credentials{}
		for key, value := range source.credentials {
			if key == "supported_endpoint_modes" {
				continue
			}
			stripped[key] = value
		}
		source.credentials = stripped
		return
	}
	if reading.Status == capabilitydomain.ModesMissing {
		defaults := accountscore.DefaultEndpointModesForDomain(string(derived), source.providerCode, source.accountType, importCapabilityPredicate(source))
		if len(defaults) == 0 {
			source.Push(accountscore.CapabilityDomainUnsupportedError(source.providerCode, string(derived)).Error())
			return
		}
		seeded := accountscore.Credentials{}
		for key, value := range source.credentials {
			seeded[key] = value
		}
		seeded["supported_endpoint_modes"] = accountscore.AnySlice(defaults)
		source.credentials = seeded
	}
}

// assertImportCapabilityDomainBounds 是 M2 导入严格校验的第二段：归一化后的
// 最终声明集 ⊆ 推导域允许集，越界（含混合能力包）以 per-account message 报
// 冲突（item failed → CanImport=false），不静默裁剪。五域声明面退役：五域
// 不做 ⊆ allowed 校验（含「该供应商不支持该域」空集臂——域开通由执行链
// Store.Create 的矩阵门承担）。
func assertImportCapabilityDomainBounds(source *NormalizedImportAccount, providers map[string]*ImportProvider) {
	if source.capabilityDomain == "" || !importCapabilityContextResolvable(source, providers) ||
		accountscore.EndpointModesDeclarationRetired(source.capabilityDomain) {
		return
	}
	allowed := accountscore.AllowedEndpointModes(source.capabilityDomain, source.providerCode, source.accountType, importCapabilityPredicate(source))
	if len(allowed) == 0 {
		source.Push(accountscore.CapabilityDomainUnsupportedError(source.providerCode, source.capabilityDomain).Error())
		return
	}
	declared := StoredEndpointModes(source.credentials["supported_endpoint_modes"])
	if outliers := accountscore.OutOfDomainModes(declared, allowed); len(outliers) > 0 {
		source.Push(accountscore.CapabilityDomainOutlierError(source.capabilityDomain, outliers).Error())
	}
}

// importCapabilityContextResolvable 判定推导所需的 provider/协议档案上下文
// 是否已落定（applyImportAccountProtocolProfileDefaults 之后）；供应商未知或
// 档案未落定时跳过域校验（validateImportProviderAndBasics 已按既有文案报
// 失败）。
func importCapabilityContextResolvable(source *NormalizedImportAccount, providers map[string]*ImportProvider) bool {
	provider, ok := providers[source.providerCode]
	if !ok || provider == nil {
		return false
	}
	profile := importProviderProfileFor(provider, source.providerProtocolProfileID)
	return profile != nil && profile.providerCode == source.providerCode && profile.enabled
}

func importCapabilityPredicate(source *NormalizedImportAccount) accountscore.ProtocolPredicate {
	return accountscore.ProtocolPredicate{
		ProviderCode:              source.providerCode,
		ProtocolCode:              source.protocolCode,
		ProtocolVersion:           source.protocolVersion,
		ProviderProtocolProfileID: source.providerProtocolProfileID,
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
	} else if profile := resolveImportAccountProtocolProfile(source, provider); profile != nil && !accountscore.ContainsString(profile.accountTypes, source.accountType) {
		source.Push("供应商协议档案 " + profile.name + " 不支持账户类型 " + source.accountType)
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

// resolveImportAccountProtocolProfile mirrors resolveImportAccountProtocolProfile.
func resolveImportAccountProtocolProfile(source *NormalizedImportAccount, provider *ImportProvider) *importProviderProfile {
	requestedProfileID := strings.TrimSpace(source.providerProtocolProfileID)
	if requestedProfileID == "" {
		source.Push("账户 providerProtocolProfileId 不能为空")
		return nil
	}
	profile := importProviderProfileFor(provider, requestedProfileID)
	if profile == nil {
		source.Push("供应商 " + source.providerCode + " 未配置协议档案")
		return nil
	}
	if profile.providerCode != source.providerCode {
		source.Push("协议档案 " + profile.id + " 不属于供应商 " + source.providerCode)
		return nil
	}
	if !profile.enabled {
		source.Push("供应商协议档案已停用：" + profile.name)
		return nil
	}
	source.providerProtocolProfileID = profile.id
	source.protocolCode = profile.protocolCode
	source.protocolVersion = profile.protocolVersion
	return profile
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
	// 映射校验（矩阵/遮蔽/目标支持项/自然键）：包内恰好一条连接时以它的
	// endpointModes 喂参；否则由尾段连接校验失败，此处不猜连接事实。
	if len(source.modelMappings) > 0 && len(source.connections) == 1 {
		if err := s.deps.ValidateModelMappings(source.modelMappings, source.supportedModelItems, source.capabilityDomain, source.connections[0].EndpointModes); err != nil {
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
func markDuplicateImportItems(accounts []importAccountPlan, skipDuplicates bool) {
	seenName := map[string]int{}
	for index := range accounts {
		plan := &accounts[index]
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

// anySliceOrNil mirrors the facade write.go helper: nil for empty input,
// widened []any otherwise.
func anySliceOrNil(values []string) any {
	if len(values) == 0 {
		return nil
	}
	return accountscore.AnySlice(values)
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

	// 2. Proxy refs created during this run resolve onto their accounts.
	for index := range plan.accounts {
		account := &plan.accounts[index]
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
	for index := range plan.accounts {
		account := &plan.accounts[index]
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
			for index := range plan.accounts {
				account := &plan.accounts[index]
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

	plan.result.Accounts = renderImportAccountItems(plan.accounts)
	plan.result.Proxies = renderImportProxyItems(plan.proxies)
	plan.result.Imported = true
	plan.result.CanImport = false
	return nil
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
		ProviderCode: source.providerCode,
		Name:         source.name,
		AccountType:  source.accountType,
		Credentials:  source.credentials,
		// v27（设计 §11.5）：支持项走对象载体（名字 + matchMode）进创建链的
		// buildSupportModelSet；字符串载体仅作程序化兜底，两者不同时提交。
		SupportedModelItems: source.supportedModelItems,
		ModelMappings:       source.modelMappings,
		Tags:                source.tags,
	}
	// B1 断点批（设计 §8 wire schema）：连接集合与健康检查三件套的连接维度
	// 入参随导入负载进 Store.Create 全流程落库（计划层已把缺省报为
	// per-account message，缺省值不会到达执行链）。
	input.Connections = source.connections
	if source.healthCheckConnectionPresetCode != "" {
		preset := source.healthCheckConnectionPresetCode
		input.HealthCheckConnectionPresetCode = &preset
	}
	// M2 导入严格校验：包内推导域随创建负载落列，执行链经 Store.Create 对
	// ⊆ allowed 重验（不信任预览结果）。
	input.CapabilityDomain = source.capabilityDomain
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
	if source.healthCheckEndpointMode != "" {
		text := source.healthCheckEndpointMode
		input.HealthCheckEndpointMode = &text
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
