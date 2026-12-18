// Package accountstransfer is the import/export & batch-edit subdomain of the
// accounts slice (REFACTOR-0005 阶段 C): the M09 import preview/confirm
// pipeline (native + Sub2API + NewAPI/One-API + CLIProxyAPI/YAML source
// adapters), the account export document builder, the batch edit
// context/update family and the batch post-commit side-effect chain (dispatch
// revision family advance, lookup/stats/gateway invalidation). The HTTP
// surface (m09_routes.go), the write-path normalization (write-side
// credentials/endpoint-mode normalization), the provider model catalog and the
// schedule evaluation logic stay in the accounts facade, which consumes this
// package through the forwarded Store methods (transfer_subdomain_bridge.go).
//
// 依赖方向约束：accountstransfer 只 import accountscore（中立类型层），不
// import accounts 门面；Store 能力经 accountscore.StoreBase 窄端口由门面装配
// 注入，跨域能力（写面 Create/replace*、列表分页取 id、供应商目录断言、凭据
// 归一化、可用性时间计划求值、上游地址安全策略）经 Deps 函数端口注入（门面
// 每次调用以活字段构造 Service，兼容测试克隆 Store 后替换字段的语义）。
package accountstransfer

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// 账户仅支持绑定代理池：账户写面（批量/家庭等）拒绝已退役直接代理字段
// proxyProfileId 的统一 400 文案。
const (
	accountProxyProfileRetiredMessage       = "账户仅支持绑定代理池（proxyPoolId），请先在代理池中配置成员"
	accountImportProxyProfileRetiredMessage = "账户仅支持绑定代理池（proxyPoolRef/proxyPoolId）"
)

// Deps bundles the cross-domain function ports the transfer family needs from
// the facade (each adapter closes over the live Store, so composition-root
// tests that clone a Store and swap fields keep observing the clone).
type Deps struct {
	// Writer is the narrow write port (facade write.go/tags.go surface): the
	// shared create path (Store.Create; the transfer executor projects the
	// created id/status) plus the satellite replace helpers inside the caller's
	// transaction.
	Writer AccountWriter
	// ListExportPage mirrors Store.ListPage narrowed to the export collection
	// loop: request-order visible account ids plus the pagination flag.
	ListExportPage func(ctx context.Context, access accountscore.AccessScope, options accountscore.ListOptions) (ids []string, hasMore bool, err error)
	// ValidateSupportModelSet mirrors accounts 根 buildSupportModelSet
	// （supported_models.go，自定义模型与模型映射设计 §5.2/§5.3）：支持项语法、
	// 同名跨模式冲突（409）、去重、上限、非空与 exact 锚点。目录不是门禁（§3），
	// 旧目录断言（AssertSupportedModelsInProviderCatalog /
	// AssertModelMappingsInProviderCatalog）已随 P2b2 拆除，批量/导入链统一走
	// 本端口 + ValidateModelMappings。
	ValidateSupportModelSet func(items []accountscore.SupportedModelInput) error
	// ValidateModelMappings mirrors accounts 根 validateAndResolveModelMappings
	// （supported_models.go，§6.2/§11.6）：源语法/模式、10 pair 矩阵 + 文本族
	// 连接 mode 门、五域 capability_domain 门、目标支持项名字解析、精确→通配/
	// 左右恒等拒绝、映射源遮蔽 409、自然键唯一。connectionModes 是账户唯一
	// 启用连接的 endpoint modes。
	ValidateModelMappings func(mappings []accountscore.ModelMapping, items []accountscore.SupportedModelInput, capabilityDomain string, connectionModes []string) error
	// ReplaceAccountHealthCheckModel mirrors Store.replaceAccountHealthCheckModel
	// （supported_models.go）：批量事务内按支持项名字回填
	// accounts.health_check_supported_model_id。调用方保证名字属于事务内最终
	// 支持项 exact 集合；授权实例账户不得调用（实例检查模型恒 NULL）。
	ReplaceAccountHealthCheckModel func(ctx context.Context, q accountscore.Queryer, accountID, modelName, nowISO string) error
	// NormalizeCredentialsForWrite mirrors NormalizeAccountCredentialsForWrite
	// (credentials_normalize.go stays a facade surface per 设计 v2). 请求覆盖
	// 两字段的值域校验（token 形状 + 协议族全集）在其内部执行，批量域不再有
	// 独立的覆盖断言端口（2026-10-18 简化定案）。
	NormalizeCredentialsForWrite func(value accountscore.Credentials, defaults *accountscore.EndpointModeDefaultContext) (accountscore.Credentials, error)
	// NormalizeErrorHandlingRules mirrors normalizeAccountErrorHandlingRules
	// (error_policy.go).
	NormalizeErrorHandlingRules func(value any) ([]any, error)
	// NormalizeResponseInspectionRules mirrors
	// normalizeAccountResponseInspectionRules (response_inspection.go).
	NormalizeResponseInspectionRules func(value any) ([]any, error)
	// NormalizeErrorHandlingRuleOverrides mirrors
	// normalizeAccountErrorPolicyOverridesForWrite (error_policy.go DD2-D4)：
	// 错误处理规则覆盖的形状归一与 rule_index 上界判定（上界 = 同批提交的专属
	// 规则数，AI账户批量编辑设计 §4.1/§7）。
	NormalizeErrorHandlingRuleOverrides func(value any, ruleCount int) ([]any, error)
	// ApplyExtendedAccountUpdate 在调用方事务内按单账户 PATCH 同一写链执行
	// 批量扩展字段（协议/探测/余额走 patchBody commitAndFinish=false 臂，锁死
	// 走事务内 LockConfig 配置臂），expectedConfigRevision 是批量 CAS（或扩展
	// 链前序写）之后的当前版本（AI账户批量编辑设计 §7）。nil 端口在未使用
	// 扩展字段时不影响既有路径；使用扩展字段时端口缺席按错误返回（500）。
	ApplyExtendedAccountUpdate func(ctx context.Context, tx *sql.Tx, accountID string, expectedConfigRevision int64, input ExtendedAccountUpdate, access accountscore.AccessScope) (*ExtendedAccountUpdateResult, error)
	// FinishExtendedAccountUpdate 消费 ApplyExtendedAccountResult.Token 的
	// 提交后动作（余额快照清理、运行态清理与缓存失效）；必须在批量事务提交后
	// 调用，内部 best-effort（失败只留痕，不改变已提交结果）。
	FinishExtendedAccountUpdate func(ctx context.Context, result *ExtendedAccountUpdateResult)
	// NormalizeTagNames mirrors normalizeAccountTagNamesInput (write.go).
	NormalizeTagNames func(value any) ([]string, error)
	// NormalizeSupportedModels 解析批量提交的支持项数组（v2 对象数组
	// {model, matchMode}；accounts 根 normalizeSupportedModelItemsInput）。
	// 旧字符串数组的临时兼容在 P5 前端切换后删除。
	NormalizeSupportedModels func(value any) ([]accountscore.SupportedModelInput, error)
	// AssertSupportedModelsRequired mirrors assertSupportedModelsRequired
	// (write.go)：判定当前支持项名字集合非空（批量「不修改」时的前置检查）。
	AssertSupportedModelsRequired func(models []string) error
	// AssertSafeUpstreamBaseURL mirrors assertSafeUpstreamBaseURL
	// (upstream_base_url.go): the runtime-config-backed upstream security
	// policy behind the source adapters.
	AssertSafeUpstreamBaseURL func(value string) error
	// StatusQueryValue mirrors statusQueryValue (routes.go list query parser).
	StatusQueryValue func(value string) string
	// SchedulableQueryValue mirrors schedulableQueryValue (routes.go).
	SchedulableQueryValue func(value string) string
	// NewResourceID mirrors the facade free function newID(prefix) (crypto.go):
	// the import resource creators bypass the store-injected newID clock
	// (阶段 B 忠实度先例), so the port closes over the free function.
	NewResourceID func(prefix string) string
	// NormalizeSchedule mirrors NormalizeSchedule (schedule.go stays a facade
	// surface; the availability schedule types are accountscore values).
	NormalizeSchedule func(input any) (*accountscore.AvailabilitySchedule, error)
	// ParseScheduleJSON mirrors ParseScheduleJSON (schedule.go).
	ParseScheduleJSON func(raw string) (*accountscore.AvailabilitySchedule, error)
	// ScheduleJSON mirrors ScheduleJSON (schedule.go).
	ScheduleJSON func(schedule *accountscore.AvailabilitySchedule) (string, bool)
	// ScheduleStatus mirrors ScheduleStatus (schedule.go).
	ScheduleStatus func(schedule *accountscore.AvailabilitySchedule, now time.Time) (string, bool)
	// NextScheduleCheckAt mirrors NextScheduleCheckAt (schedule.go).
	NextScheduleCheckAt func(schedule *accountscore.AvailabilitySchedule, now time.Time) (string, bool)
	// LockProxyPoolForWrite mirrors Store.lockProxyPoolForWrite（代理池设计
	// §6.1/§6.7）：写账户行之前 FOR UPDATE 锁池行（锁序 池→账户→租约，与
	// 请求时重分配同序）；池不存在/停用按 §8.6 ValidationError（400）拒绝。
	LockProxyPoolForWrite func(ctx context.Context, q accountscore.Queryer, poolID string) error
	// SelectProxyPoolMemberForWrite mirrors Store.selectProxyPoolMemberForWrite
	// （同一事务经共享 proxyresolve 选成员；健康全 dead 返回空串 = 允许绑定
	// 但无租约；ErrPoolUnavailable/ErrPoolEmpty 已折算为 §8.6 校验错误）。
	SelectProxyPoolMemberForWrite func(ctx context.Context, q accountscore.Queryer, poolID string) (string, error)
	// AssignAccountProxyPoolLease mirrors Store.assignAccountProxyPoolLease
	// （generation 取 juhe_business.account_proxy_lease_generation_seq）。
	AssignAccountProxyPoolLease func(ctx context.Context, q accountscore.Queryer, accountID, poolID, memberProfileID, reason string) error
	// ClearAccountProxyPoolLease mirrors Store.clearAccountProxyPoolLease
	// （解绑/改绑替换前删除旧租约；幂等）。
	ClearAccountProxyPoolLease func(ctx context.Context, q accountscore.Queryer, accountID string) error
	// CacheInvalidator is the nil-safe post-commit invalidation port of the
	// batch edit (batch_effects.go); the facade passes its live Store field so
	// SetCacheInvalidator wiring keeps working.
	CacheInvalidator CacheInvalidator
}

// AccountWriter is the narrow write port the transfer family consumes on the
// facade write surface (REFACTOR-0005 阶段 C：transfer→Create 经窄写接口收敛).
type AccountWriter interface {
	// CreateAccount mirrors Store.Create; the executor only consumes the
	// created id and status (the facade adapter projects CreateResult).
	CreateAccount(ctx context.Context, input accountscore.CreateInput, access accountscore.AccessScope) (accountID, status string, err error)
	// CreateFamily mirrors Store.CreateFamily（父子账户设计 §5.2/§10.4）：
	// 父容器 + 全部子账户同一事务，任一失败整族回滚。导入执行器按族调用。
	CreateFamily(ctx context.Context, input accountscore.FamilyCreateInput, access accountscore.AccessScope) (*accountscore.FamilyCreateResult, error)
	// ReplaceAccountSupportedModels mirrors
	// Store.replaceAccountSupportedModels (write.go).
	ReplaceAccountSupportedModels(ctx context.Context, q accountscore.Queryer, accountID, providerCode string, items []accountscore.SupportedModelInput, nowISO string) error
	// ReplaceAccountModelMappings mirrors
	// Store.replaceAccountModelMappings (write.go).
	ReplaceAccountModelMappings(ctx context.Context, q accountscore.Queryer, accountID, providerCode string, mappings []accountscore.ModelMapping, nowISO string) error
	// ReplaceTags mirrors Store.replaceAccountTags (tags.go); the batch call
	// site ignores the returned tag summaries.
	ReplaceTags(ctx context.Context, q accountscore.Queryer, accountID, systemAccountID string, tagNames []string, nowISO string) error
}

// Service carries the import/export & batch-edit subdomain state: the injected
// Store capability port plus the cross-domain function ports.
type Service struct {
	store accountscore.StoreBase
	deps  Deps
}

// New builds the subdomain service over the injected Store capability port.
func New(store accountscore.StoreBase, deps Deps) *Service {
	return &Service{store: store, deps: deps}
}

// ---- transfer-local generic helpers（门面同名小工具的镜像副本：纯泛用工具，
// 无域逻辑，行为恒等；其余小工具随迁文件自带） ----

func textString(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

// textListQuery mirrors the facade routes.go helper: split comma separated
// query values into a trimmed list.
func textListQuery(values []string) []string {
	out := []string{}
	for _, value := range values {
		for _, item := range strings.Split(value, ",") {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}
