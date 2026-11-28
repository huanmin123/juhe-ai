package accountscore

import "strings"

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

// ConnectionInput 是创建/PATCH/导入共享的连接行载荷（供应商与上游协议面重构
// 设计 §8）：connectionPresetCode 是账户内自然键（连接 ID 永不由客户端提交，
// 服务端确定性生成），baseUrl 走 §2.1 registry 数据驱动 validator，
// endpointModes 对话域连接必须非空且 ⊆ AllowedModes(domain, preset,
// account_type, oauth_type)，五域（上游接口能力设计 §3）缺省（nil）合法，
// enabled 必须显式提交。ProtocolSurfaceCode 是 §8 的可选回显字段（纯媒体连接
// 为空）；非空时必须等于 registry preset surface。
type ConnectionInput struct {
	ConnectionPresetCode string
	ProtocolSurfaceCode  string
	BaseURL              string
	EndpointModes        []string
	Enabled              bool
}

// ParseConnectionInput 解析 §8 connections[] 元素（camelCase 键集：必填
// connectionPresetCode/baseUrl/enabled + 可选 protocolSurfaceCode 回显 +
// endpointModes（上游接口能力设计 §3 五域退役：键缺失放行为 nil，对话域连接
// 的非空与组合校验由 resolveConnectionSet 分域承担；键存在时仍必须是非空字符
// 串数组）；未知键拒绝）。管理面路由、导入计划与公开面共用本解析器，不造
// 第二份。
func ParseConnectionInput(object map[string]any) (ConnectionInput, bool) {
	text := func(value any) string {
		if text, ok := value.(string); ok {
			return strings.TrimSpace(text)
		}
		return ""
	}
	connection := ConnectionInput{
		ConnectionPresetCode: text(object["connectionPresetCode"]),
		ProtocolSurfaceCode:  text(object["protocolSurfaceCode"]),
		BaseURL:              text(object["baseUrl"]),
	}
	if connection.ConnectionPresetCode == "" || connection.BaseURL == "" {
		return ConnectionInput{}, false
	}
	enabled, ok := object["enabled"].(bool)
	if !ok {
		return ConnectionInput{}, false
	}
	connection.Enabled = enabled
	rawModes, present := object["endpointModes"]
	if present {
		list, ok := rawModes.([]any)
		if !ok || len(list) == 0 {
			return ConnectionInput{}, false
		}
		for _, mode := range list {
			modeText := text(mode)
			if modeText == "" {
				return ConnectionInput{}, false
			}
			connection.EndpointModes = append(connection.EndpointModes, modeText)
		}
	}
	for key := range object {
		switch key {
		case "connectionPresetCode", "protocolSurfaceCode", "baseUrl", "endpointModes", "enabled":
		default:
			return ConnectionInput{}, false
		}
	}
	return connection, true
}

// CreateInput is the validated create payload (accountCreateSchema subset the
// store consumes); nil pointers mean the field was absent.
type CreateInput struct {
	ProviderCode              string
	ProviderProtocolProfileID string
	Name                      string
	AccountType               string
	Credentials               Credentials
	// SupportedModelItems 是管理 API / 导入 / 克隆统一的支持项载荷（自定义模型
	// 与模型映射设计 §11.2，camelCase supportedModels 对象数组
	// {model, matchMode}）；nil 或空 = 创建拒绝（创建表单必须显式提交至少一项）。
	// 旧的字符串载体已随 P5 前端切换删除，本字段是唯一支持项入参。
	SupportedModelItems     []SupportedModelInput
	HealthCheckModel        *string
	HealthCheckEndpointMode *string
	// HealthCheckConnectionPresetCode 是 §8 健康检查三件套的连接维度入参
	//（camelCase healthCheckConnectionPresetCode）：必须解析到最终连接集合中
	// 一行 enabled 连接（服务端同事务解析为 health_check_connection_id）。
	// 克隆上下文由源账户 health_check_connection_id 反解 preset 注入。
	HealthCheckConnectionPresetCode *string
	// Connections 是 §8 创建载荷的连接集合（camelCase connections）：非空必填
	// （克隆载荷由源账户连接行综合）；写入序 accounts → account_connections →
	// account_endpoint_modes → … → UPDATE health 三字段（§2.1 复合外键事务
	// 闭环）。
	Connections   []ConnectionInput
	ModelMappings []ModelMapping
	Tags          []string
	Status        CreationStatus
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
}

// EndpointModeDefaultContext mirrors the exported credential write context
// (credentials_normalize.go): the resolved provider/protocol identity the
// write-side normalization resolves endpoint modes against. A nil context at
// the facade entry means Node's `{ accountType }` fallback.
//
// CapabilityDomain 是写路径的能力域（camelCase capabilityDomain 解析值；五域
// 退役设计 §3）：凭据归一化按它分路——五域（image/audio/video/embedding/
// rerank）剥离 supported_endpoint_modes 键且不播种默认集，chat（含空串缺省）
// 保持既有归一化语义。草稿类调用方（余额草稿/手工测试草稿）不携带域，按
// chat 缺省处理，行为不变。
type EndpointModeDefaultContext struct {
	ProviderCode              string
	AccountType               string
	ClientCompatibility       string
	ProtocolCode              string
	ProtocolVersion           string
	ProviderProtocolProfileID string
	CapabilityDomain          string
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
