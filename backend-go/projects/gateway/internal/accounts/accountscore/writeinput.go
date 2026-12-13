package accountscore

// Write-path input contracts shared between the facade write surface and the
// accountstransfer subdomain (REFACTOR-0005 阶段 C 下沉). These are pure DTO
// definitions — the normalization/validation logic that consumes them stays in
// the facade (设计 v2：写入侧归一化留门面) and reaches the transfer subdomain
// through the Deps function ports.

// CreationStatus mirrors accountCreationStatusInput: the user-facing creation
// choice plus the derived guarded write flags (Node overrides the body fields
// with these in accounts.routes.ts).
type CreationStatus struct {
	Status                 string
	SkipInitialHealthCheck bool
	Schedulable            bool
}

// AccountCreationStatusInput mirrors accountCreationStatusInput.
func AccountCreationStatusInput(value any) CreationStatus {
	status := "pending_test"
	if text, ok := value.(string); ok && (text == "active" || text == "disabled") {
		status = text
	}
	return CreationStatus{
		Status:                 status,
		SkipInitialHealthCheck: status == "active",
		Schedulable:            status == "active",
	}
}

// manualModeCreationStatuses 是手动模式账户允许的创建/编辑状态词表（设计 §4/§8）：
// 关闭后台自动探测的账户只有「正常 / 异常」两态，disabled 是人工停用操作。
var manualModeCreationStatuses = map[string]bool{
	"active": true, "error": true, "disabled": true,
}

// ManualModeForbiddenStatuses 是手动模式账户禁止落库的过程态集合：创建/编辑
// 提交这些状态按 400 拒绝（设计 §4 二态健康状态）。
var ManualModeForbiddenStatuses = map[string]bool{
	"pending_test": true, "temporary_unavailable": true, "rate_limited": true, "quality_isolated": true,
}

// IsManualModeAllowedCreationStatus 报告状态是否在手动模式词表内。
func IsManualModeAllowedCreationStatus(status string) bool {
	return manualModeCreationStatuses[status]
}

// ManualModeCreationStatus mirrors AccountCreationStatusInput for manual-mode
// accounts (设计 §8 创建/导入语义): explicit active/error/disabled keep the
// value, the pending_test sentinel default (or any non-wordlist remnant that
// passed the caller's wordlist gate) derives active + schedulable and skips
// the initial activation check — 手动模式一律不产生 pending_test，真实流量
// 即验收。
func ManualModeCreationStatus(status string) CreationStatus {
	if !manualModeCreationStatuses[status] {
		status = "active"
	}
	return CreationStatus{
		Status:                 status,
		SkipInitialHealthCheck: true,
		Schedulable:            status == "active",
	}
}

// CreateInput is the validated create payload (accountCreateSchema subset the
// store consumes); nil pointers mean the field was absent.
//
// 账户唯一形态（OAuth 退场与协议单选改造）：providerCode + capabilityDomain +
// protocolFamily + 单个 baseUrl + API Key 凭据 + supportedModels[] +
// healthCheckModel。连接 preset、端点形态与健康检查形态全部由服务端按
// registry 派生，创建载荷不再携带 connections[]/endpointModes/
// healthCheckConnectionPresetCode/healthCheckEndpointMode。
type CreateInput struct {
	// ProviderCode 是账户连接驱动身份（写侧载荷键名保持 providerCode 兼容形
	// 态；落库为 connection_driver_code 连接驱动列，vendor_code 列已停写）。
	// 空串 = 管理面通用中转账户（connection_driver_code = generic，
	// 2026-12-02 账户去供应商化）；公开 API 仍要求显式提交。
	ProviderCode string
	Name         string
	// Protocols 是账户支持协议集合（camelCase protocols，仅 chat 域）：
	// chat_completions / responses / messages / generate_content，去重后至少
	// 1 个；空 = [chat_completions]（通用账户）或沿用 ProtocolFace/
	// ProtocolFamily（十家真实厂商）。通用账户每个出现的协议族落一条连接，
	// 连接 modes = 该族所选面的 ProtocolFaceModes 并集。
	Protocols []string
	// TestProtocol 是测试协议（camelCase testProtocol，仅 chat 域）：必须 ∈
	// 最终支持协议集合；空 = Protocols[0]。落 accounts.protocol_face，并决定
	// health_check_connection_id / health_check_endpoint_mode。
	TestProtocol *string
	// ProtocolFamily 是协议族单选（openai/anthropic/gemini/media）。与
	// CapabilityDomain 一起解析唯一 preset；空串按该 vendor×domain 的注册
	// 顺序取首个协议族（公开面等未显式选择的调用方兼容路径）。
	ProtocolFamily string
	// ProtocolFace 是旧单协议键（camelCase protocolFace）：Protocols 缺省时
	// 等价于 protocols=[protocolFace] + testProtocol=protocolFace；显式提交
	// Protocols 时忽略本键。零值语义见 Protocols。
	ProtocolFace *string
	// BaseURL 是账户连接的上游地址。十家真实厂商 = 版本根（空串回退 registry
	// preset 默认值）；通用中转账户 = 用户填写的站点根（可含路径前缀，末尾
	// /v1 或 /v1beta 写入时归一），写面按协议族派生连接版本根。服务端只接受
	// 绝对 http/https URL。
	BaseURL     string
	Credentials Credentials
	// SupportedModelItems 是管理 API / 导入 / 克隆统一的支持项载荷（自定义模型
	// 与模型映射设计 §11.2，camelCase supportedModels 对象数组
	// {model, matchMode}）；nil 或空 = 创建拒绝（创建表单必须显式提交至少一项）。
	// 旧的字符串载体已随 P5 前端切换删除，本字段是唯一支持项入参。
	SupportedModelItems []SupportedModelInput
	HealthCheckModel    *string
	ModelMappings       []ModelMapping
	Tags                []string
	Status              CreationStatus
	// RawCreationStatus 是哨兵归一化前的原始状态词（camelCase status 原文）：
	// AccountCreationStatusInput 把未知值折叠成 pending_test，手动模式词表
	// （active/error/disabled）需要显式值时读本字段；body 解析器填写，
	// 程序化调用方留空时写面回落 Status.Status。
	RawCreationStatus string
	// PreservePendingTest keeps an import's explicit pending_test state. Normal
	// media creation uses the domain default active; import is the deliberate
	// exception because imported credentials have not been checked locally.
	PreservePendingTest bool
	ConcurrencyLimit    *int
	// RPMLimit 是账户级每分钟请求上限（AI账户每分钟请求上限设计 §3，camelCase
	// rpmLimit / DB rpm_limit）：nil = 未提交（缺省 0），0 = 不限制，正整数 =
	// 自然分钟窗口内的最大成功派发次数。写面校验整数 >= 0，负数 400。
	RPMLimit             *int
	Priority             *int
	SuperPriorityEnabled *bool
	FallbackEnabled      *bool
	ProxyProfileID       *string
	// ProxyPoolID 是代理池绑定入参（代理池设计 §8.3，camelCase proxyPoolId）：
	// 与 ProxyProfileID 互斥（写入面同时非空 400 proxy_target_conflict）；
	// nil/空白 = 无池绑定。绑池账户的粘性租约由创建事务写入
	// account_proxy_leases（reason=initial；健康全 dead 时无租约，首次请求
	// 解析时补租约）。
	ProxyPoolID          *string
	GroupID              *string
	AccountExpiresAt     *string
	AvailabilitySchedule any
	Notes                *string
	BalanceQueryEnabled  bool
	// BalanceQueryConfigCanonical carries the normalized config JSON (the
	// create body parser already ran normalizeAccountBalanceConfig, exactly
	// like the Node route); nil means the request did not include a config.
	BalanceQueryConfigCanonical *string
	// TemporaryUnavailableContinuousProbeEnabled mirrors the
	// normalizeOptionalBooleanInput tri-state: nil = not provided (defaults
	// to enabled), false persists the explicit opt-out.
	TemporaryUnavailableContinuousProbeEnabled *bool
	// BackgroundProbeEnabled mirrors the 账户级后台自动探测总开关 tri-state
	// (AI账户后台自动探测总开关设计 §2/§8): nil = not provided (defaults to
	// enabled), false persists manual mode. Clone contexts inherit the source
	// account's value when the payload omits the key; media-domain accounts
	// reject an explicit false at the write surface (域不适用该开关).
	BackgroundProbeEnabled *bool
	// ExpeditedRecoveryEnabled mirrors the expedited-recovery tri-state:
	// nil = not provided (persists 0), true persists 1 after the owner quota
	// assertion (AI账户特供快速恢复通道设计 §8.1/§9). Clone contexts and the
	// import planner never set it, so cloned/imported rows stay unmarked.
	ExpeditedRecoveryEnabled *bool
	// CapabilityDomain 是请求解析后的能力域（M2 D6 保存规则）：camelCase
	// capabilityDomain，缺省/空串由写路径按 chat 处理；非法值由入口 400
	// 「能力域无效」。导入执行器按包内推导域写入；授权实例等未赋值调用方
	// 落 chat（与列 NOT NULL DEFAULT 'chat' 同语义）。
	CapabilityDomain string
	// CloneSourceID 是 M2 克隆契约的可选源账户 ID（camelCase cloneSourceId）：
	// 非空时由路由层经 FindCloneContext 加载源账户并断言目标域 = 源域；
	// 不携带 = 普通新建。
	CloneSourceID *string
	// FamilyID 是父子账户一期的父容器归属（设计 §4.2）：非空 = 子账户，
	// 由族创建内核在同一事务内填写；普通创建保持 nil，落 family_id NULL。
	FamilyID *string
}

// EndpointModeDefaultContext 是凭据写入的端点形态派生上下文：协议族单选后
// 端点形态由 preset 唯一派生，上下文只携带 provider、preset 与能力域。
// CapabilityDomain 是写路径的能力域（五域退役设计 §3）：五域（image/audio/
// video/embedding/rerank）剥离 supported_endpoint_modes 键且不播种默认集，
// chat（含空串缺省）保持既有归一化语义。
type EndpointModeDefaultContext struct {
	ProviderCode     string
	Preset           string
	CapabilityDomain string
}

// Tag validation limits（原门面 store.go maxTagNameLength/maxTagsPerAccount，
// 导入域标签解析器共用；门面保留同名常量别名）.
const (
	MaxTagNameLength  = 40
	MaxTagsPerAccount = 24
)

// MaxInt4 是 accounts 表 PostgreSQL int4 配置列可写入的最大值（T173：并发上限/
// 优先级与 rpmLimit 同型收口，避免超界由数据库转换错误变成 500）。
const MaxInt4 = 2147483647

// MaxRPMLimit 是 accounts.rpm_limit（PostgreSQL int4）可写入的最大值（DR-37）。
// 管理面 create/PATCH/批量/导入统一按此上界返回 400，避免超出 int4 时由数据库
// 报错变成 500；公开 API 另有更严格的 0..1000000 契约，UI 另按 9999 硬限展示。
const MaxRPMLimit = MaxInt4

// AccountHealthCheckEndpointModes mirrors the allowed health-check endpoint
// mode set（原门面 write.go accountHealthCheckEndpointModes 常量表，导入域字段
// 解析器共用；门面保留同名别名）。M2 媒体生命周期定案：白名单增补
// video_create（DB CHECK 已允许），仅写侧落值词表，不改变任何检查执行路径。
//
// v8-A 对话域纯粹化白名单核对结论（计划 §对话域纯粹化，2026-10-13）：
//   - audio_transcription_json 已在本白名单（M1 同步音频批），v8-A 归音频域
//     lane 集后语义不变——健康检查默认仍落 audio_speech，纯转写账户显式选
//     audio_transcription_json（既有白名单语义，无代码变化）。
//   - realtime_session 与 video_create 仅为持久化诊断形态：无自动探针执行器
//     （周期候选白名单 J1 与人工测试 options 均不含这两个值），写侧仍允许
//     落值，使只声明实时会话/视频能力的账户可以创建；DB CHECK 词表同样
//     包含这两个值。
//   - 2026-11-20 向量/重排协议补齐批同口径增补 embeddings_json / rerank_json：
//     纯向量或纯重排账户没有 chat/media 检查形态，健康检查三件套必须能落到
//     新 mode 才能创建；两者同样只作记录值、不派发自动探针。
//
// 2026-11-21 连接测试收口：白名单与 DB CHECK 的 27 值完全对齐——连接测试账户
// 的检查形态只是持久化记录值（探测由连通性规格另选），媒体任务查询/内容/取消
// 与 count_tokens/embed_content 等输入型形态都必须可落库，否则只声明这些
// 形态的账户无法创建。
var AccountHealthCheckEndpointModes = map[string]bool{
	"images_json": true, "chat_json": true, "chat_sse": true,
	"responses_json": true, "responses_sse": true,
	"messages_json": true, "messages_sse": true,
	"message_token_counting": true,
	"generate_content_json":  true, "generate_content_sse": true,
	"interactions_json": true, "interactions_sse": true,
	"count_tokens": true, "embed_content": true,
	"embeddings_json": true, "rerank_json": true,
	"audio_speech": true, "audio_transcription_json": true,
	"video_create": true, "video_get": true, "video_content": true, "video_cancel": true,
	"audio_job_create": true, "audio_job_get": true, "audio_job_content": true, "audio_job_cancel": true,
	"realtime_session": true,
}
