package gatewayrouting

// RouteStrategyMode consts mirror the four writable modes. 超级分组不是路由
// 模式：super 目标由 GroupBindingRow.GroupKind 表达，模式仍为四种之一。
const (
	RouteStrategyModeNormal     = "normal"
	RouteStrategyModeWeighted   = "weighted"
	RouteStrategyModeFailover   = "failover"
	RouteStrategyModeRoundRobin = "round_robin"
)

// Row status values (storage/gateway-api-key.repository.ts).
const (
	RowStatusActive   = "active"
	RowStatusDisabled = "disabled"
)

// GroupAccessType values (openai-account-selector.types.ts).
const (
	GroupAccessTypeOwner      = "owner"
	GroupAccessTypeAuthorized = "authorized"
)

// GatewayRequestEndpointFamily mirrors the Node GatewayRequestEndpointFamily
// union (domain/types.ts).
const (
	EndpointFamilyChatCompletions  = "chat_completions"
	EndpointFamilyResponses        = "responses"
	EndpointFamilyMessages         = "messages"
	EndpointFamilyGenerateContent  = "generate_content"
	EndpointFamilyStreamGenerate   = "stream_generate_content"
	EndpointFamilyCountTokens      = "count_tokens"
	EndpointFamilyEmbedContent     = "embed_content"
	EndpointFamilyInteractions     = "interactions"
	EndpointFamilyGeminiModelsPath = "models"
	// 五域独立域族（自定义模型与模型映射设计 §6.2）：与 gatewayopenai /
	// gatewaypreauth 同码。
	EndpointFamilyImages     = "images"
	EndpointFamilyEmbeddings = "embeddings"
	EndpointFamilyRerank     = "rerank"
)

// NormalGatewayModelRouteSource mirrors the Node
// NormalGatewayModelRouteSource union: where the routed model was resolved
// from.
type NormalGatewayModelRouteSource string

const (
	RouteSourceAccountMapping  NormalGatewayModelRouteSource = "account_mapping"
	RouteSourceCatalogProvider NormalGatewayModelRouteSource = "catalog_provider"
)

// APIKeyRow mirrors storage/gateway-api-key.repository.ts
// GatewayApiKeyRow, restricted to the fields the routing layer reads.
type APIKeyRow struct {
	ID                      string
	SystemAccountID         string
	RouteStrategyID         string
	RouteStrategyMode       string
	RouteStrategyConfigJSON string
	SelectedGroupID         string
	Status                  string
	GroupBindings           []GroupBindingRow
}

// GroupBindingRow mirrors storage/gateway-api-key.repository.ts
// GatewayApiKeyGroupBindingRow. Weight is a pointer because Node treats
// undefined/null weight as the default 1 while rejecting out-of-range
// integers (normalizeApiKeyGroupBindingWeight).
type GroupBindingRow struct {
	ID              string
	APIKeyID        string
	SystemAccountID string
	GroupID         string
	Priority        int64
	Weight          *int64
	Status          string
	GroupEnabled    int64 // Node group_enabled !== 0 marks the group enabled.
	// GroupKind / MemberGroupIDs 承载超级分组目标（超级分组设计 §4.2）：
	// standard 组为空；super 组携带按 priority 排序的 enabled 成员组 ID。
	// DisabledMemberGroupIDs 只用于审计 member_disabled，不进入候选展开。
	GroupKind              string
	MemberGroupIDs         []string
	DisabledMemberGroupIDs []string
}

// GroupUsageAccessMetadata mirrors storage/openai-account-selector.types.ts
// GroupUsageAccessMetadata. Tri-state optional booleans stay pointers.
type GroupUsageAccessMetadata struct {
	GroupOwnerSystemAccountID      string
	GroupAccessType                string
	GroupType                      string
	SchedulingPolicy               string
	GroupAuthorizationID           string
	GroupAuthorizationExpiresAt    string
	GroupAuthorizationSourceType   string
	GroupAuthorizationSourceTeamID string
}

// UpstreamAccount is the routing-layer projection of Node
// OpenAIAccountSecret (the same projection philosophy as
// internal/gatewayanthropic.UpstreamAccount). It carries exactly the fields
// the model filter and selection result need; credential material stays in
// the dispatch layer. SupportedModels 是 exact 支持项具体名；
// SupportedPatterns 是 prefix 支持项的带星完整模式（自定义模型与模型映射
// 设计 §5.1/§6.4，模型过滤经 §6.4 解析消费）。
type UpstreamAccount struct {
	ID                        string
	ProviderCode              string
	ProviderProtocolProfileID string
	ProtocolCode              string
	ProtocolVersion           string
	SupportedModels           []string
	SupportedPatterns         []string
	ModelMappings             []gatewayAccountModelMapping
}

// gatewayAccountModelMapping mirrors the AccountModelMapping row shape the
// mapping resolver consumes. It is declared locally (instead of importing
// internal/gatewayopenai's type) so this package stays the single owner of
// its row vocabulary; the projection to gatewayopenai.RuntimeAccount happens
// in runtimeAccount(). SourceMatchMode / UpstreamMatchMode 是映射源与目标
// 支持项的匹配模式（空值按 exact 解释；prefix 原名带末尾星号）。
type gatewayAccountModelMapping struct {
	SourceModel            string
	SourceMatchMode        string
	SourceEndpointFamily   string
	UpstreamModel          string
	UpstreamMatchMode      string
	UpstreamEndpointFamily string
	Enabled                *bool
	RuntimeSource          string
	RuntimeRouteRuleID     string
}

// ResponseInspectionPolicySummary mirrors
// storage/response-inspection-policy.repository.ts
// ResponseInspectionPolicySummary. The normal-route slice always emits an
// empty slice (Node sets responseInspectionPolicies: []); the concrete
// policy materialization belongs to the inspection slices.
type ResponseInspectionPolicySummary struct {
	ID           string
	DefaultRule  bool
	Editable     bool
	Name         string
	Enabled      bool
	Priority     int64
	ScopeType    string
	ProtocolCode string
	ProviderCode string
	Notes        string
	CreatedAt    string
	UpdatedAt    string
}
