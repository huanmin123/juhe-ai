package accountscore

// 父子账户（AI账户父子账户与多Key容器设计 §4）的中立类型层：父容器创建入参、
// canonical shared_config 形状与创建结果。写入实现留在 accounts 门面，
// import/export 子域只消费这些类型，避免 transfer→accounts 反向依赖。

// FamilySharedConfig 是 account_families.shared_config 的 canonical JSON
// （设计 §4.1/§7.1）：只承载父层共享配置，不含连接身份（providerCode/
// protocolFamily/connectionPresetCode/capabilityDomain 是父表顶层列）、
// Base URL/分组/到期顶层列，也不含 api_key/name/status。
type FamilySharedConfig struct {
	Protocols        []string              `json:"protocols,omitempty"`
	TestProtocol     string                `json:"testProtocol,omitempty"`
	SupportedModels  []SupportedModelInput `json:"supportedModels,omitempty"`
	HealthCheckModel string                `json:"healthCheckModel,omitempty"`

	// ProxyProfileID / ProxyPoolID 是目标环境内的本地绑定 ID；导入/导出
	// wire 使用 proxyRef / proxyPoolRef，由 transfer 层解析映射。
	ProxyProfileID string `json:"proxyProfileId,omitempty"`
	ProxyPoolID    string `json:"proxyPoolId,omitempty"`

	Tags                                       []string `json:"tags,omitempty"`
	AvailabilitySchedule                       any      `json:"availabilitySchedule,omitempty"`
	TemporaryUnavailableContinuousProbeEnabled *bool    `json:"temporaryUnavailableContinuousProbeEnabled,omitempty"`
	BackgroundProbeEnabled                     *bool    `json:"backgroundProbeEnabled,omitempty"`

	ModelMappings           []ModelMapping `json:"modelMappings,omitempty"`
	ServiceTierOverride     string         `json:"serviceTierOverride,omitempty"`
	ReasoningEffortOverride string         `json:"reasoningEffortOverride,omitempty"`

	ErrorPolicyRules           []any `json:"errorPolicyRules,omitempty"`
	ErrorHandlingRuleOverrides []any `json:"errorHandlingRuleOverrides,omitempty"`
	ResponseInspectionRules    []any `json:"responseInspectionRules,omitempty"`
}

// FamilyCreateInput 是父容器 + 子账户的同事务创建入参。Members 的
// FamilyID/GroupID/BaseURL/AccountExpiresAt 由 CreateFamily 统一覆盖或校验，
// 调用方不需要重复填写。
type FamilyCreateInput struct {
	Name                 string
	BaseURL              string
	GroupID              string
	AccountExpiresAt     *string
	ProviderCode         string
	ProtocolFamily       string
	CapabilityDomain     string
	ConnectionPresetCode string
	SharedConfig         string
	FamilyTier           int
	SuperPriorityEnabled bool
	FallbackEnabled      bool
	LockEnabled          bool
	Members              []CreateInput
}

// FamilyMemberCreateResult 是单个子账户在族事务内的创建结果。
type FamilyMemberCreateResult struct {
	ID             string
	Status         string
	ConfigRevision int64
}

// FamilyCreateResult 是族创建成功后的汇总；成员顺序与入参一致。
type FamilyCreateResult struct {
	FamilyID             string
	OwnerSystemAccountID string
	ConfigRevision       int64
	Members              []FamilyMemberCreateResult
}
