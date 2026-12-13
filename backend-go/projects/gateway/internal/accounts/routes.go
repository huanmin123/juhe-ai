package accounts

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// modelPrefixQueryValue 解析「模型系列」查询参数（账户列表模型系列筛选与
// vendor_code 退役设计 §3.1：管理面与公开面同契约）：TrimSpace 后空串 /
// all = 不过滤；非空值长度界 3..60（按字符数，与公开面 parseOptionalQuery
// String 同口径；下界 3 为 2026-12-08 用户裁决——十家厂商 code 与 vendorinfer
// 展开前缀最短均为 3 字，更短只产生超宽匹配噪声），越界返回错误文案。
func modelPrefixQueryValue(query url.Values) (string, string) {
	value := strings.TrimSpace(query.Get("modelPrefix"))
	if value == "" || value == "all" {
		return "", ""
	}
	if utf8.RuneCountInString(value) < 3 {
		return "", "modelPrefix 长度不能少于 3 个字符"
	}
	if utf8.RuneCountInString(value) > 60 {
		return "", "modelPrefix 长度不能超过 60"
	}
	return value, ""
}

// Deps bundles the M08 slice collaborators. Authorized carries the M10
// authorized-instance reader (authz slice via AuthorizedAccountReader);
// Mount injects it into the store, so composition roots only set the field.
type Deps struct {
	Store      *Store
	Auth       *authsys.Deps
	Sink       authsys.OperationLogSink
	Authorized AuthorizedAccountReader
	// TestDispatch is the manual-test dispatch port (test_effects.go); Mount
	// injects it into the store, so composition roots only set the field.
	TestDispatch TestDispatchEffects
	// Log 可选（nil 时跳过日志）：writeError / writeM11ReadError 等以 500
	// 响应吞掉原始错误（客户端只见「服务器内部错误」），裸 println 会绕过
	// JSONL 日志管道——这里提供落点（对齐 apikeys 先例），Mount 会同步接线
	// 到 Store（authorized 读路径），未接线时静默。（BUG-0248）
	Log *slog.Logger
}

// Mount wires the accounts route family: admin surface on /accounts
// (requireAdmin) and the forceSelfAccessScope mirror on /my-accounts (Node
// mounts the same router at both prefixes; my-* pins the scope to the caller
// and drops any systemAccountId query).
func (d *Deps) Mount(k *kernel.Kernel) {
	d.Store.SetAuthorizedReader(d.Authorized)
	// BUG-0248：authorized 读路径的降级日志走 Store（无 Deps 上下文），
	// 这里与 SetAuthorizedReader 同位接线。
	d.Store.SetLogger(d.Log)

	prefix := "/__aisys__/api"
	admin := d.Auth.RequireAdmin
	self := d.Auth.RequireSession(true)

	// Reads (Node list/options routes read the scope query without parsing).
	// provider-counts 端点随 vendor_code 退役整体删除（账户列表模型系列筛选与
	// vendor_code 退役设计 §4.1：前端已不调用，供应商维度计数面退场）。
	k.Register("GET "+prefix+"/accounts", admin(d.listHandler(false)))
	k.Register("GET "+prefix+"/accounts/options", admin(d.optionsHandler(false)))
	// connector-options 只读投影（设计 §304）：登录用户可读、管理面/个人面
	// 共用单一路由，挂载细节见 connector_options_routes.go。
	d.mountConnectorOptionsRoute(k, prefix)
	k.Register("GET "+prefix+"/accounts/tags", admin(d.scoped(d.tags)))
	k.Register("DELETE "+prefix+"/accounts/tags/{tagId}", admin(d.scoped(d.deleteTag)))
	k.Register("GET "+prefix+"/accounts/{id}", admin(d.scoped(d.detail)))
	k.Register("GET "+prefix+"/accounts/{id}/edit-basic", admin(d.scoped(d.detail)))
	k.Register("GET "+prefix+"/accounts/{id}/clone-context", admin(d.scoped(d.cloneContext)))
	k.Register("POST "+prefix+"/accounts", d.mountGuarded(d.create, "accounts.create", false))
	// 批量创建（AI账户多key退役与批量多账户创建设计 §6）：多 Key 退役后多把
	// Key 场景由整批原子创建 N 个单 Key 账户承接；权限面与单创建一致
	//（accounts.create，owner-scoped）。公开面 my-accounts 不提供批量端点。
	k.Register("POST "+prefix+"/accounts/batch", d.mountGuarded(d.createBatch, "accounts.create", false))
	k.Register("PATCH "+prefix+"/accounts/{id}", admin(d.scoped(d.patchBasic)))
	k.Register("PATCH "+prefix+"/accounts/{id}/tags", admin(d.scoped(d.patchTags)))
	k.Register("POST "+prefix+"/accounts/{id}/lock", d.mountGuarded(d.lock(true), "accounts.lock", false))
	k.Register("POST "+prefix+"/accounts/{id}/unlock", d.mountGuarded(d.lock(false), "accounts.unlock", false))
	k.Register("POST "+prefix+"/accounts/{id}/lock-config", d.mountGuarded(d.lockConfig, "accounts.lock-config", false))
	k.Register("DELETE "+prefix+"/accounts/{id}", admin(d.scoped(d.remove)))

	// M09 batch/import/export family (registered on the shared Node router,
	// so both surfaces expose it).
	k.Register("POST "+prefix+"/accounts/batch-edit-context", admin(d.batchEditContextHandler(false)))
	k.Register("POST "+prefix+"/accounts/batch-update", admin(d.batchUpdateHandler(false)))
	k.Register("POST "+prefix+"/accounts/import/preview", admin(d.importPreviewHandler(false)))
	k.Register("POST "+prefix+"/accounts/import/confirm", d.mountGuarded(d.importConfirmHandler(false), "accounts.import", false))
	k.Register("POST "+prefix+"/accounts/export", admin(d.exportHandler(false)))

	// Runtime-reset family (维护者 6f9739e96, account-detail.routes.ts).
	d.mountRuntimeResetRoutes(k, prefix)

	// Account test diagnostic family (account-test-dispatch.routes.ts +
	// account-test-session.routes.ts + account-test-status.routes.ts; the
	// Node routers mount on the shared accounts surface, so both surfaces
	// expose it).
	d.wireTestEffects()
	d.mountTestRoutes(k)

	// M11 advanced/balance/traffic/return/dispatch/group family.
	d.mountM11Routes(k, prefix)

	// 父子账户成员端点（P3 读面）：管理面与用户面同构。
	d.mountFamilyMemberRoutes(k, prefix)

	// Self surface (forceSelfAccessScope).
	k.Register("GET "+prefix+"/my-accounts", self(d.listHandler(true)))
	k.Register("GET "+prefix+"/my-accounts/options", self(d.optionsHandler(true)))
	k.Register("GET "+prefix+"/my-accounts/tags", self(d.scoped(d.tags)))
	k.Register("DELETE "+prefix+"/my-accounts/tags/{tagId}", self(d.scoped(d.deleteTag)))
	k.Register("GET "+prefix+"/my-accounts/{id}", self(d.scoped(d.detail)))
	k.Register("GET "+prefix+"/my-accounts/{id}/edit-basic", self(d.scoped(d.detail)))
	k.Register("GET "+prefix+"/my-accounts/{id}/clone-context", self(d.scoped(d.cloneContext)))
	k.Register("POST "+prefix+"/my-accounts", d.mountGuarded(d.create, "accounts.create", true))
	k.Register("PATCH "+prefix+"/my-accounts/{id}", self(d.scoped(d.patchBasic)))
	k.Register("PATCH "+prefix+"/my-accounts/{id}/tags", self(d.scoped(d.patchTags)))
	k.Register("POST "+prefix+"/my-accounts/{id}/lock", d.mountGuarded(d.lock(true), "accounts.lock", true))
	k.Register("POST "+prefix+"/my-accounts/{id}/unlock", d.mountGuarded(d.lock(false), "accounts.unlock", true))
	k.Register("POST "+prefix+"/my-accounts/{id}/lock-config", d.mountGuarded(d.lockConfig, "accounts.lock-config", true))
	k.Register("DELETE "+prefix+"/my-accounts/{id}", self(d.scoped(d.remove)))
	k.Register("POST "+prefix+"/my-accounts/batch-edit-context", self(d.batchEditContextHandler(true)))
	k.Register("POST "+prefix+"/my-accounts/batch-update", self(d.batchUpdateHandler(true)))
	k.Register("POST "+prefix+"/my-accounts/import/preview", self(d.importPreviewHandler(true)))
	k.Register("POST "+prefix+"/my-accounts/import/confirm", d.mountGuarded(d.importConfirmHandler(true), "accounts.import", true))
	k.Register("POST "+prefix+"/my-accounts/export", self(d.exportHandler(true)))
}

// scoped wraps a handler with the parseRequestScopeQuery contract: an explicit
// blank systemAccountId query value is rejected with 400 系统账号 ID 不能为空.
func (d *Deps) cloneContext(w http.ResponseWriter, r *http.Request) {
	context, err := d.Store.FindCloneContext(r.Context(), r.PathValue("id"), requestScope(r))
	if err != nil {
		var forbidden *CloneInteractionForbiddenError
		var conflict *CloneInteractionConflictError
		if errors.As(err, &forbidden) {
			kernel.WriteError(w, http.StatusForbidden, forbidden.Message)
			return
		}
		if errors.As(err, &conflict) {
			kernel.WriteError(w, http.StatusConflict, conflict.Error())
			return
		}
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	if context == nil {
		kernel.WriteError(w, http.StatusNotFound, "账户不存在")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	kernel.WriteOK(w, context, "")
}

func (d *Deps) scoped(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !scopeQueryOK(r) {
			kernel.WriteBadRequest(w, "系统账号 ID 不能为空")
			return
		}
		next(w, r)
	})
}

// scopeQueryOK mirrors parseRequestScopeQuery: an explicit systemAccountId
// query value must survive trimming.
func scopeQueryOK(r *http.Request) bool {
	values := r.URL.Query()["systemAccountId"]
	if len(values) == 0 {
		return true
	}
	return strings.TrimSpace(values[0]) != ""
}

// adminScope mirrors getRequestAccessScope(query.systemAccountId) for admins.
func adminScope(r *http.Request) AccessScope {
	auth := authsys.AuthContextFrom(r)
	filter := strings.TrimSpace(r.URL.Query().Get("systemAccountId"))
	if filter == "all" {
		filter = ""
	}
	return AccessScope{ViewerID: auth.SystemAccountID, IsAdmin: true, FilterID: filter}
}

// selfScope mirrors forceSelfAccessScope: the query-scoped account id is
// dropped and the scope is pinned to the authenticated caller.
func selfScope(r *http.Request) AccessScope {
	auth := authsys.AuthContextFrom(r)
	return AccessScope{ViewerID: auth.SystemAccountID}
}

func requestScope(r *http.Request) AccessScope {
	auth := authsys.AuthContextFrom(r)
	if auth != nil && (auth.Role == "admin" || auth.Role == "super_admin") {
		return adminScope(r)
	}
	return selfScope(r)
}

func operationMode(access AccessScope) string {
	if access.IsAdmin {
		return "admin"
	}
	return "self"
}

func setNoStoreHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

// listHandler pins the access scope per surface: my-* is forceSelfAccessScope
// even for admins (Node mounts the same router with the scope-forcing
// middleware).
func (d *Deps) listHandler(selfOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		access := selfScope(r)
		if !selfOnly {
			access = requestScope(r)
		}
		d.list(w, r, access, selfOnly)
	}
}

// optionsHandler mirrors listHandler for the options surface.
func (d *Deps) optionsHandler(selfOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		access := selfScope(r)
		if !selfOnly {
			access = requestScope(r)
		}
		d.options(w, r, access)
	}
}

func (d *Deps) list(w http.ResponseWriter, r *http.Request, access AccessScope, selfOnly bool) {
	query := r.URL.Query()
	// domain 过滤（AI 账户能力域拆分 M1 读通道，管理面 /accounts 与用户面
	// /my-accounts 共用本处理器）：空缺省=不过滤，"all" 与 modelPrefix/type
	// 的既有语义一致视为不过滤，其余非四枚举值按既有参数错误语义 400 拒绝
	// （不让越界值静默退化成全量列表，M2 域菜单依赖该错误面暴露路由错位）。
	domain := strings.TrimSpace(query.Get("domain"))
	if _, ok := accountscore.NormalizeAccountCapabilityDomain(domain); !ok && domain != "all" {
		kernel.WriteBadRequest(w, "账户能力域过滤参数无效")
		return
	}
	if domain == "all" {
		domain = ""
	}
	// modelPrefix 是「模型系列」前缀过滤（账户列表模型系列筛选与 vendor_code
	// 退役设计 §3.1，替代退役的 providerCode 等值参数）：空 / all = 不过滤；
	// 长度界 1..60 越界 400（与公开面同契约）。旧 providerCode 参数退役不再
	// 接受（等值语义已不存在，未知查询键静默忽略与其余可选查询键口径一致）。
	modelPrefix, modelPrefixIssue := modelPrefixQueryValue(query)
	if modelPrefixIssue != "" {
		kernel.WriteBadRequest(w, modelPrefixIssue)
		return
	}
	options := ListOptions{
		Sorts:                     parseSortQuery(query["sorts"]),
		IDs:                       textListQuery(query["ids"]),
		Page:                      integerQueryValue(query.Get("page")),
		PageSize:                  integerQueryValue(query.Get("pageSize")),
		Keyword:                   strings.TrimSpace(query.Get("keyword")),
		ModelPrefix:               modelPrefix,
		ProviderProtocolProfileID: strings.TrimSpace(query.Get("providerProtocolProfileId")),
		GroupID:                   strings.TrimSpace(query.Get("groupId")),
		TagIDs:                    textListQuery(query["tagIds"]),
		Type:                      strings.TrimSpace(query.Get("type")),
		Status:                    statusQueryValue(query.Get("status")),
		Schedulable:               schedulableQueryValue(query.Get("schedulable")),
		Domain:                    domain,
		// 公开面 /my-accounts 一期保持平铺账户视图：不返回不可操作的父行，
		// 子账户维持 P3 之前的可见形态（设计 §1.3/§15，复审 M4）。
		FlatFamilyView: selfOnly,
	}
	result, err := d.Store.ListPage(r.Context(), access, options)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, result, "")
}

func (d *Deps) options(w http.ResponseWriter, r *http.Request, access AccessScope) {
	query := r.URL.Query()
	// modelPrefix 与列表同契约（设计 §3.1）：模型系列前缀过滤，空 / all = 不过
	// 滤；长度界 1..60 越界 400（与列表、公开面同口径）。
	modelPrefix, modelPrefixIssue := modelPrefixQueryValue(query)
	if modelPrefixIssue != "" {
		kernel.WriteBadRequest(w, modelPrefixIssue)
		return
	}
	options := ListOptions{
		IDs:                       textListQuery(query["ids"]),
		Page:                      integerQueryValue(query.Get("page")),
		PageSize:                  optionLimitValue(query.Get("limit")),
		Keyword:                   strings.TrimSpace(query.Get("keyword")),
		ModelPrefix:               modelPrefix,
		ProviderProtocolProfileID: strings.TrimSpace(query.Get("providerProtocolProfileId")),
		GroupID:                   strings.TrimSpace(query.Get("groupId")),
		TagIDs:                    textListQuery(query["tagIds"]),
		Type:                      strings.TrimSpace(query.Get("type")),
		Status:                    statusQueryValue(query.Get("status")),
		Schedulable:               schedulableQueryValue(query.Get("schedulable")),
	}
	summaries, err := d.Store.ListOptionSummaries(r.Context(), access, options)
	if err != nil {
		d.writeError(w, err)
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, summaries, "")
}

func (d *Deps) tags(w http.ResponseWriter, r *http.Request) {
	summaries, err := d.Store.ListTags(r.Context(), requestScope(r))
	if err != nil {
		d.writeError(w, err)
		return
	}
	kernel.WriteOK(w, summaries, "")
}

func (d *Deps) deleteTag(w http.ResponseWriter, r *http.Request) {
	deleted, err := d.Store.DeleteTag(r.Context(), r.PathValue("tagId"), requestScope(r))
	if err != nil {
		d.writeError(w, err)
		return
	}
	if !deleted {
		kernel.WriteError(w, http.StatusNotFound, tagNotFoundMessage)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (d *Deps) detail(w http.ResponseWriter, r *http.Request) {
	detail, err := d.Store.FindEditBasicDetail(r.Context(), r.PathValue("id"), requestScope(r))
	if err != nil {
		d.writeError(w, err)
		return
	}
	if detail == nil {
		kernel.WriteError(w, http.StatusNotFound, "账户不存在")
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, detail, "")
}

// requireCreateAccess 统一 create / createBatch 的登录与 scope 预检。
func (d *Deps) requireCreateAccess(w http.ResponseWriter, r *http.Request) bool {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return false
	}
	if !scopeQueryOK(r) {
		kernel.WriteBadRequest(w, "系统账号 ID 不能为空")
		return false
	}
	return true
}

// assertCreateCloneDomain M2 克隆契约（create 与 createBatch 共用）：
// cloneSourceId 携带时复用 clone-context 的访问范围/归属/授权实例禁克隆判定
// 加载源账户（源不存在/已删除/越权 404，授权实例 403，读取不稳定 409），并
// 断言目标域 = 源域；随后走普通创建全量校验。不携带该字段 = 普通新建。
// 返回 false 表示错误响应已写出。
func (d *Deps) assertCreateCloneDomain(w http.ResponseWriter, r *http.Request, input CreateInput) bool {
	if input.CloneSourceID == nil {
		return true
	}
	context, err := d.Store.FindCloneContext(r.Context(), *input.CloneSourceID, requestScope(r))
	if err != nil {
		var forbidden *CloneInteractionForbiddenError
		var conflict *CloneInteractionConflictError
		if errors.As(err, &forbidden) {
			kernel.WriteError(w, http.StatusForbidden, forbidden.Message)
			return false
		}
		if errors.As(err, &conflict) {
			kernel.WriteError(w, http.StatusConflict, conflict.Error())
			return false
		}
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return false
	}
	if context == nil {
		kernel.WriteError(w, http.StatusNotFound, "账户不存在")
		return false
	}
	requestedDomain := input.CapabilityDomain
	if strings.TrimSpace(requestedDomain) == "" {
		requestedDomain = accountscore.CapabilityDomainChat
	}
	if context.CapabilityDomain != requestedDomain {
		kernel.WriteBadRequest(w, "克隆账户能力域必须与源账户一致")
		return false
	}
	return true
}

func (d *Deps) create(w http.ResponseWriter, r *http.Request) {
	if !d.requireCreateAccess(w, r) {
		return
	}
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	d.createFromBody(w, r, body)
}

// createFromBody 是单账户创建的共享主体（create 与 createBatch 单 Key 分支
// 共用）：schema 解析、克隆域断言、Store.Create、操作日志与 201 响应。
func (d *Deps) createFromBody(w http.ResponseWriter, r *http.Request, body map[string]any) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	input, message := createBody(body)
	if message != "" {
		kernel.WriteBadRequest(w, message)
		return
	}
	if !d.assertCreateCloneDomain(w, r, input) {
		return
	}
	result, err := d.Store.Create(r.Context(), input, requestScope(r))
	if err != nil {
		d.writeError(w, err)
		return
	}
	if d.Sink != nil {
		access := requestScope(r)
		credentials := safeCredentialsChange(body["credentials"])
		d.Sink.Record(authsys.OperationLogEntry{
			ActorSystemAccountID:          auth.SystemAccountID,
			ActorUsername:                 auth.Username,
			ActorDisplayName:              auth.DisplayName,
			ActorRole:                     auth.Role,
			OperationScopeSystemAccountID: result.OwnerSystemAccountID,
			Mode:                          operationMode(access),
			Module:                        "accounts",
			Action:                        "create",
			OperationKey:                  "accounts.create",
			ResourceType:                  "account",
			ResourceID:                    result.ID,
			ResourceName:                  result.Name,
			Summary:                       "创建 AI 账户：" + result.Name,
			Changes: append([]authsys.OperationLogChange{
				{Field: "name", Label: "名称", After: result.Name},
				{Field: "providerCode", Label: "供应商", After: strings.TrimSpace(textString(body["providerCode"]))},
				{Field: "type", Label: "账户类型", After: strings.TrimSpace(textString(body["type"]))},
				{Field: "status", Label: "状态", After: result.Status},
			}, credentials),
			Viewers: []authsys.OperationLogViewer{
				{SystemAccountID: result.OwnerSystemAccountID, Reason: "resource_owner"},
			},
		}, r)
	}
	setNoStoreHeaders(w)
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{
		"data":    map[string]any{"id": result.ID, "status": result.Status, "configRevision": result.ConfigRevision},
		"message": "",
	})
}

// batchCreateAPIKeysBody 提取批量创建专用键 apiKeys（不在创建 schema 白名单
// 内，提取后从 body 移除再走 createBody 严格解析）。缺失 = 无列表（纯单 Key
// 表单提交）；非数组形态 400。
func batchCreateAPIKeysBody(body map[string]any) ([]any, string) {
	value, exists := body["apiKeys"]
	if !exists || value == nil {
		return nil, ""
	}
	list, ok := value.([]any)
	if !ok {
		return nil, "apiKeys 必须是字符串数组"
	}
	return list, ""
}

// createBatch 是批量创建入口（AI账户多key退役与批量多账户创建设计 §6）：
// 请求体 = 现有创建 payload + apiKeys 列表，服务端 trim 去重合并表单
// credentials.api_key 为待创建 Key 列表；单 Key（0/1 把）等价普通创建，2..20
// 把在单事务内整批原子创建 N 个编号账户，任一失败整批回滚。
func (d *Deps) createBatch(w http.ResponseWriter, r *http.Request) {
	if !d.requireCreateAccess(w, r) {
		return
	}
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	relationMode := "independent"
	if rawMode, exists := body["relationMode"]; exists {
		mode, ok := rawMode.(string)
		if !ok {
			kernel.WriteBadRequest(w, "relationMode 必须是字符串")
			return
		}
		relationMode = strings.TrimSpace(mode)
		if relationMode != "" && relationMode != "independent" && relationMode != "family" {
			kernel.WriteBadRequest(w, "relationMode 只支持 independent 或 family")
			return
		}
		if relationMode == "" {
			relationMode = "independent"
		}
	}
	delete(body, "relationMode")
	rawAPIKeys, message := batchCreateAPIKeysBody(body)
	if message != "" {
		kernel.WriteBadRequest(w, message)
		return
	}
	delete(body, "apiKeys")
	input, message := createBody(body)
	if message != "" {
		kernel.WriteBadRequest(w, message)
		return
	}
	if !d.assertCreateCloneDomain(w, r, input) {
		return
	}
	keys, err := mergeBatchCreateAPIKeys(input, rawAPIKeys)
	if err != nil {
		d.writeError(w, err)
		return
	}
	var result *BatchCreateResult
	if relationMode == "family" {
		// 父子模式：1..20 把 Key 都创建 1 个父容器 + N 个子账户；父子同一
		// 事务，任一失败整族回滚（设计 §5.1，v5 先于本入口上线）。
		result, err = d.Store.CreateBatchFamily(r.Context(), input, keys, requestScope(r))
	} else if len(keys) <= 1 {
		// 单 Key 分支（设计 §6「1 把时等价普通创建」的实现选择）：唯一 Key
		// 合并回表单 credentials.api_key 后复用既有 POST /accounts 单创建链，
		// 语义与现状完全一致，不加编号；0 把时同样落入单创建链的
		// 「API Key不能为空」400。
		if len(keys) == 1 {
			credentials, _ := body["credentials"].(map[string]any)
			if credentials == nil {
				credentials = map[string]any{}
			}
			credentials["api_key"] = keys[0]
			body["credentials"] = credentials
		}
		d.createFromBody(w, r, body)
		return
	} else {
		result, err = d.Store.CreateBatch(r.Context(), input, keys, requestScope(r))
	}
	if err != nil {
		d.writeError(w, err)
		return
	}
	if d.Sink != nil {
		auth := authsys.AuthContextFrom(r)
		access := requestScope(r)
		// 一次批量操作记录 N 个账户 id：主目标只承载操作本身，逐账户走
		// Targets（Relation=created，契约形状与 batch-update 的 targets 一致）。
		targets := make([]authsys.OperationLogTarget, 0, len(result.Accounts)+1)
		names := make([]string, 0, len(result.Accounts)+1)
		if result.Family != nil {
			names = append(names, result.Family.Name)
			targets = append(targets, authsys.OperationLogTarget{
				TargetType:                 "account_family",
				TargetID:                   result.Family.ID,
				TargetName:                 result.Family.Name,
				TargetOwnerSystemAccountID: result.OwnerSystemAccountID,
				Relation:                   "created",
			})
		}
		for _, item := range result.Accounts {
			names = append(names, item.Name)
			targets = append(targets, authsys.OperationLogTarget{
				TargetType:                 "account",
				TargetID:                   item.ID,
				TargetName:                 item.Name,
				TargetOwnerSystemAccountID: result.OwnerSystemAccountID,
				Relation:                   "created",
			})
		}
		credentials := safeCredentialsChange(body["credentials"])
		summary := fmt.Sprintf("批量创建 AI 账户：%d 个账户（%s）", len(result.Accounts), strings.Join(names, "、"))
		resourceType := "account"
		resourceName := "AI 账户批量创建"
		if result.Family != nil {
			summary = fmt.Sprintf("创建父子账户：1 个父账户 + %d 个子账户（%s）", len(result.Accounts), result.Family.Name)
			resourceType = "account_family"
			resourceName = "AI 父子账户创建"
		}
		d.Sink.Record(authsys.OperationLogEntry{
			ActorSystemAccountID:          auth.SystemAccountID,
			ActorUsername:                 auth.Username,
			ActorDisplayName:              auth.DisplayName,
			ActorRole:                     auth.Role,
			OperationScopeSystemAccountID: result.OwnerSystemAccountID,
			Mode:                          operationMode(access),
			Module:                        "accounts",
			Action:                        "create",
			OperationKey:                  "accounts.create",
			ResourceType:                  resourceType,
			ResourceName:                  resourceName,
			Summary:                       summary,
			Changes: append([]authsys.OperationLogChange{
				{Field: "name", Label: "名称", After: strings.Join(names, "、")},
				{Field: "providerCode", Label: "供应商", After: strings.TrimSpace(textString(body["providerCode"]))},
				{Field: "type", Label: "账户类型", After: strings.TrimSpace(textString(body["type"]))},
				{Field: "status", Label: "状态", After: result.Accounts[0].Status},
			}, credentials),
			Targets: targets,
			Viewers: []authsys.OperationLogViewer{
				{SystemAccountID: result.OwnerSystemAccountID, Reason: "resource_owner"},
			},
		}, r)
	}
	setNoStoreHeaders(w)
	data := map[string]any{"accounts": result.Accounts}
	if result.Family != nil {
		data["family"] = result.Family
	}
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{
		"data":    data,
		"message": "",
	})
}

func (d *Deps) patchBasic(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	input, message := patchBody(body)
	if message != "" {
		kernel.WriteBadRequest(w, message)
		return
	}
	d.runPatch(w, r, auth, input, "update", "更新 AI 账户：", "")
}

func (d *Deps) patchTags(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	input, message := tagsPatchBody(body)
	if message != "" {
		kernel.WriteBadRequest(w, message)
		return
	}
	d.runPatch(w, r, auth, input, "update_tags", "更新账户标签：", "tags")
}

func (d *Deps) runPatch(w http.ResponseWriter, r *http.Request, auth *authsys.AuthContext, input PatchInput, action, summaryPrefix, onlyField string) {
	result, err := d.Store.Patch(r.Context(), r.PathValue("id"), input, requestScope(r))
	if err != nil {
		d.writeError(w, err)
		return
	}
	if result == nil {
		kernel.WriteError(w, http.StatusNotFound, "账户不存在")
		return
	}
	if d.Sink != nil && len(result.Changes) > 0 {
		access := requestScope(r)
		changes := []authsys.OperationLogChange{}
		for _, change := range result.Changes {
			if onlyField != "" && change.Field != onlyField {
				continue
			}
			changes = append(changes, safeChange(change.Field, accountPatchChangeLabel(change.Field), change.Before, change.After))
		}
		if len(changes) > 0 {
			d.Sink.Record(authsys.OperationLogEntry{
				ActorSystemAccountID:          auth.SystemAccountID,
				ActorUsername:                 auth.Username,
				ActorDisplayName:              auth.DisplayName,
				ActorRole:                     auth.Role,
				OperationScopeSystemAccountID: result.OwnerSystemAccountID,
				Mode:                          operationMode(access),
				Module:                        "accounts",
				Action:                        action,
				OperationKey:                  "accounts." + action,
				ResourceType:                  "account",
				ResourceID:                    result.ID,
				ResourceName:                  result.Name,
				Summary:                       summaryPrefix + result.Name,
				Changes:                       changes,
				Viewers: []authsys.OperationLogViewer{
					{SystemAccountID: result.OwnerSystemAccountID, Reason: "resource_owner"},
				},
			}, r)
		}
	}
	// 后台自动探测总开关审计事件（总开关设计 §10）：翻转沿专用 operationKey
	// 落操作日志，明细含状态归一化、特供取消、锁死解除与 pending outbox 清理
	// 计数（backgroundProbeCleanupNotes 经 PatchResult.BackgroundProbeDetails
	// 透出）。
	if d.Sink != nil && result.BackgroundProbeEvent != "" {
		access := requestScope(r)
		auditChanges := make([]authsys.OperationLogChange, 0, len(result.BackgroundProbeDetails))
		for _, detail := range result.BackgroundProbeDetails {
			auditChanges = append(auditChanges, safeChange(detail.Field, accountPatchChangeLabel(detail.Field), detail.Before, detail.After))
		}
		action := "account_background_probe_disabled"
		summary := "关闭 AI 账户后台自动探测：" + result.Name
		if result.BackgroundProbeEvent == "enabled" {
			action = "account_background_probe_enabled"
			summary = "开启 AI 账户后台自动探测：" + result.Name
		}
		d.Sink.Record(authsys.OperationLogEntry{
			ActorSystemAccountID:          auth.SystemAccountID,
			ActorUsername:                 auth.Username,
			ActorDisplayName:              auth.DisplayName,
			ActorRole:                     auth.Role,
			OperationScopeSystemAccountID: result.OwnerSystemAccountID,
			Mode:                          operationMode(access),
			Module:                        "accounts",
			Action:                        action,
			OperationKey:                  "accounts." + action,
			ResourceType:                  "account",
			ResourceID:                    result.ID,
			ResourceName:                  result.Name,
			Summary:                       summary,
			Changes:                       auditChanges,
			Viewers: []authsys.OperationLogViewer{
				{SystemAccountID: result.OwnerSystemAccountID, Reason: "resource_owner"},
			},
		}, r)
	}
	// Node PATCH route tail (accounts.routes.ts:367-369): a health-relevant
	// change dispatches the post-commit configuration probe. The
	// tags-only surface never carries those fields, so the check is harmless
	// there.
	if result.HealthCheckRequired && result.HealthCheckReason != "" {
		if effects := d.Store.runtimeResetEffectsOrNil(); effects != nil {
			effects.DispatchAccountHealthCheck(result.ID, result.HealthCheckReason)
		}
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, map[string]any{
		"id":             result.ID,
		"configRevision": result.ConfigRevision,
		"changedFields":  result.ChangedFields,
	}, "")
}

// lock returns the guarded lock/unlock handler (Node shares one route body
// over [['lock', true], ['unlock', false]]).
func (d *Deps) lock(enabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := authsys.AuthContextFrom(r)
		if auth == nil {
			kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
			return
		}
		var body map[string]any
		if !kernel.DecodeJSON(w, r, &body) {
			return
		}
		input, message := lockBody(body)
		if message != "" {
			kernel.WriteBadRequest(w, message)
			return
		}
		input.AccountID = r.PathValue("id")
		input.Enabled = enabled
		state, err := d.Store.SetLock(r.Context(), input, requestScope(r))
		if err != nil {
			d.writeError(w, err)
			return
		}
		if state == nil {
			kernel.WriteError(w, http.StatusNotFound, lockNotFoundMessage)
			return
		}
		if d.Sink != nil {
			access := requestScope(r)
			action := "unlock"
			summary := "解除锁死 AI 账户"
			before := "UNLOCKED"
			if enabled {
				action = "lock"
				summary = "锁死 AI 账户"
				before = "LOCKED_IDLE"
			}
			d.Sink.Record(authsys.OperationLogEntry{
				ActorSystemAccountID:          auth.SystemAccountID,
				ActorUsername:                 auth.Username,
				ActorDisplayName:              auth.DisplayName,
				ActorRole:                     auth.Role,
				OperationScopeSystemAccountID: access.ManageableID(),
				Mode:                          operationMode(access),
				Module:                        "accounts",
				Action:                        action,
				OperationKey:                  "accounts." + action,
				ResourceType:                  "account",
				ResourceID:                    state.AccountID,
				Summary:                       summary,
				Changes: []authsys.OperationLogChange{
					safeChange("lockState", "锁死状态", before, state.LockState),
				},
				Viewers: []authsys.OperationLogViewer{
					{SystemAccountID: access.ViewerID, Reason: "resource_owner"},
				},
			}, r)
		}
		setNoStoreHeaders(w)
		kernel.WriteOK(w, state, "")
	}
}

func (d *Deps) lockConfig(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	input, message := lockBody(body)
	if message != "" {
		kernel.WriteBadRequest(w, message)
		return
	}
	input.AccountID = r.PathValue("id")
	if input.LockDeathTimeoutSeconds == nil && input.LockRetryIntervalSeconds == nil {
		kernel.WriteBadRequest(w, "请至少提交一项锁死配置")
		return
	}
	state, err := d.Store.LockConfig(r.Context(), input, requestScope(r))
	if err != nil {
		d.writeError(w, err)
		return
	}
	if state == nil {
		kernel.WriteError(w, http.StatusNotFound, lockNotFoundMessage)
		return
	}
	if d.Sink != nil {
		access := requestScope(r)
		d.Sink.Record(authsys.OperationLogEntry{
			ActorSystemAccountID:          auth.SystemAccountID,
			ActorUsername:                 auth.Username,
			ActorDisplayName:              auth.DisplayName,
			ActorRole:                     auth.Role,
			OperationScopeSystemAccountID: access.ManageableID(),
			Mode:                          operationMode(access),
			Module:                        "accounts",
			Action:                        "lock-config",
			OperationKey:                  "accounts.lock-config",
			ResourceType:                  "account",
			ResourceID:                    state.AccountID,
			Summary:                       "更新 AI 账户锁死配置",
			Changes: []authsys.OperationLogChange{
				safeChange("lockDeathTimeoutSeconds", "锁死死期", nil, state.LockDeathTimeoutSeconds),
				safeChange("lockRetryIntervalSeconds", "锁死重试间隔", nil, state.LockRetryIntervalSeconds),
			},
			Viewers: []authsys.OperationLogViewer{
				{SystemAccountID: access.ViewerID, Reason: "resource_owner"},
			},
		}, r)
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, state, "")
}

func (d *Deps) remove(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	access := requestScope(r)
	resourceName := r.PathValue("id")
	var ownerID string
	if before, err := d.Store.FindEditBasicDetail(r.Context(), r.PathValue("id"), access); err == nil && before != nil {
		resourceName = before.Name
		ownerID = before.OwnerSystemAccountID
	}
	outcome, err := d.Store.DeleteAccount(r.Context(), r.PathValue("id"), access)
	if err != nil {
		d.writeError(w, err)
		return
	}
	if outcome == nil || !outcome.Deleted {
		kernel.WriteError(w, http.StatusNotFound, "账户不存在")
		return
	}
	if d.Sink != nil {
		d.Sink.Record(authsys.OperationLogEntry{
			ActorSystemAccountID:          auth.SystemAccountID,
			ActorUsername:                 auth.Username,
			ActorDisplayName:              auth.DisplayName,
			ActorRole:                     auth.Role,
			OperationScopeSystemAccountID: ownerID,
			Mode:                          operationMode(access),
			Module:                        "accounts",
			Action:                        "delete",
			OperationKey:                  "accounts.delete",
			ResourceType:                  "account",
			ResourceID:                    r.PathValue("id"),
			ResourceName:                  resourceName,
			Summary:                       "删除 AI 账户：" + resourceName,
			Changes: []authsys.OperationLogChange{
				safeChange("deleted", "删除状态", false, true),
			},
			Viewers: []authsys.OperationLogViewer{
				{SystemAccountID: ownerID, Reason: "resource_owner"},
			},
		}, r)
	}
	setNoStoreHeaders(w)
	if outcome.FamilyDeleted {
		kernel.WriteOK(w, map[string]any{
			"familyDeleted": true,
			"familyId":      outcome.FamilyID,
		}, "")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// mountGuarded wraps a write handler with kernel.MutationGuardMiddleware and
// the surface auth middleware (Node mutationGuard + requireAdmin /
// forceSelfAccessScope ordering).
func (d *Deps) mountGuarded(next http.HandlerFunc, operationKey string, selfOnly bool) http.Handler {
	guard := kernel.MutationGuardMiddleware(kernel.MutationGuardOptions{
		OperationKey: operationKey,
		Actor:        actorResolver,
		Scope: func(r *http.Request) (any, error) {
			return strings.TrimSpace(r.URL.Query().Get("systemAccountId")), nil
		},
		Fingerprint: func(r *http.Request) (any, error) {
			return guardFingerprint(r, operationKey), nil
		},
	})
	handler := guard(next)
	if selfOnly {
		return d.Auth.RequireSession(true)(handler)
	}
	return d.Auth.RequireAdmin(handler)
}

func actorResolver(r *http.Request) string {
	if auth := authsys.AuthContextFrom(r); auth != nil {
		return auth.SystemAccountID
	}
	return "anonymous"
}

// guardFingerprint mirrors the Node mutationGuard fingerprints: create carries
// owner/provider/type/name/credential/status, the lock family carries the
// account id and the lock configuration fields.
func guardFingerprint(r *http.Request, operationKey string) map[string]any {
	if operationKey == "accounts.create" {
		fingerprint := map[string]any{
			"owner":        strings.TrimSpace(r.URL.Query().Get("systemAccountId")),
			"providerCode": kernel.TextField(kernel.BodyField(r, "providerCode")),
			"type":         kernel.TextField(kernel.BodyField(r, "type")),
			"name":         kernel.TextField(kernel.BodyField(r, "name")),
			"credential":   credentialGuardFingerprint(kernel.BodyField(r, "credentials")),
			"status":       AccountCreationStatusInput(kernel.BodyField(r, "status")).Status,
		}
		// 批量创建（POST /accounts/batch）：apiKeys 列表参与指纹，避免不同
		// 批量提交被幂等防护误判为重复请求（列表内容只以稳定 hash 参与，
		// 不落原文）。
		if list, ok := kernel.BodyField(r, "apiKeys").([]any); ok {
			fingerprint["apiKeys"] = kernel.HashStableValue(list)
		}
		return fingerprint
	}
	if operationKey == "accounts.import" {
		return map[string]any{
			"owner":      strings.TrimSpace(r.URL.Query().Get("systemAccountId")),
			"data":       kernel.BodyField(r, "data"),
			"sourceMode": kernel.BodyField(r, "sourceMode"),
			"options":    kernel.BodyField(r, "options"),
		}
	}
	return map[string]any{
		"accountId": strings.TrimSpace(r.PathValue("id")),
		"timeout":   kernel.BodyField(r, "lockDeathTimeoutSeconds"),
		"interval":  kernel.BodyField(r, "lockRetryIntervalSeconds"),
		// 整族启停与普通状态写共用 accounts.update 防重键：status 必须参与指纹，
		// 否则 TTL 内停用后立即启用会被误判为重复请求（复审 M3）。
		"status": kernel.BodyField(r, "status"),
	}
}

// credentialGuardFingerprint mirrors the mutation-guard credential
// fingerprint: a stable hash over the credential source (never the material
// itself).
func credentialGuardFingerprint(value any) string {
	record, ok := value.(map[string]any)
	if !ok {
		return ""
	}
	source := apiKeyCredentialFingerprintSource(record)
	if strings.TrimSpace(source) == "" {
		return ""
	}
	return kernel.HashStableValue(strings.TrimSpace(source))
}

func apiKeyCredentialFingerprintSource(record map[string]any) string {
	// 单 Key 契约（多 key 退役设计 §4）：守卫指纹只看唯一 api_key；api_keys
	// 池读取随多 Key 退役删除（池键提交已在归一化写入面拒绝）。
	if text, ok := record["api_key"].(string); ok {
		return text
	}
	return ""
}

// writeMutationError maps store errors onto the Node route family contract.
func (d *Deps) writeError(w http.ResponseWriter, err error) {
	var conflict *ConflictError
	var revision *RevisionConflictError
	var batchValidation *BatchCreateError
	var validation *ValidationError
	var forbidden *editBasicForbiddenError
	var tagInUse *TagInUseError
	var batchAccess *batchAccessError
	var batchConflict *batchVersionConflictError
	switch {
	case errors.As(err, &batchConflict):
		kernel.WriteJSON(w, http.StatusConflict, map[string]string{"message": batchConflict.Error()})
	case errors.As(err, &batchValidation):
		// 批量创建结构化校验错误：与带码 ValidationError 同一 {code,message}
		// 信封，附加机器可读载荷（conflictNames / keyErrors），前端按 code
		// 分支渲染，不解析 Message 文案。
		payload := map[string]any{"code": batchValidation.Code, "message": batchValidation.Message}
		if len(batchValidation.ConflictNames) > 0 {
			payload["conflictNames"] = batchValidation.ConflictNames
		}
		if len(batchValidation.KeyErrors) > 0 {
			payload["keyErrors"] = batchValidation.KeyErrors
		}
		kernel.WriteJSON(w, http.StatusBadRequest, payload)
	case errors.As(err, &batchAccess):
		status := http.StatusNotFound
		if batchAccess.SameScope() {
			status = http.StatusBadRequest
		}
		kernel.WriteError(w, status, batchAccess.Message)
	case errors.As(err, &conflict):
		kernel.WriteError(w, http.StatusConflict, conflict.Message)
	case errors.As(err, &revision):
		status := http.StatusConflict
		if revision.Message == lockNotFoundMessage {
			status = http.StatusNotFound
		}
		if status == http.StatusConflict {
			kernel.WriteJSON(w, status, map[string]string{"message": revision.Message})
		} else {
			kernel.WriteError(w, status, revision.Message)
		}
	case errors.As(err, &validation):
		if validation.Code != "" {
			// 自定义模型与模型映射设计 §6/§11.6：公开名冲突与支持项占用是
			// 资源状态冲突，按契约以 409 + code 落线（其余带码校验错维持
			// 400，不改共享渲染通道的既有语义）。
			status := http.StatusBadRequest
			if validation.Code == codeAccountPublicModelConflict || validation.Code == codeSupportItemInUse {
				status = http.StatusConflict
			}
			kernel.WriteJSON(w, status, map[string]string{
				"code": validation.Code, "message": validation.Message,
			})
			return
		}
		kernel.WriteBadRequest(w, validation.Message)
	case errors.As(err, &forbidden):
		kernel.WriteError(w, http.StatusForbidden, forbidden.Error())
	case errors.As(err, &tagInUse):
		kernel.WriteBadRequest(w, tagInUse.Error())
	default:
		// BUG-0248：原始错误只落服务端日志（响应是通用 500 文案）。
		// writeError 的调用面跨 m09/api-key-revalidate 文件，签名保持
		// (w, err)，此处无法携带 path/id 上下文。
		if d.Log != nil {
			d.Log.Error("accounts slice internal error", "error", err.Error())
		}
		kernel.WriteError(w, http.StatusInternalServerError, "服务器内部错误")
	}
}

// scopeOwnerID mirrors resolveOperationOwner(undefined, access) for handlers
// without a resource row: admins with an explicit filter resolve to the
// filter, everything else to the caller.
func scopeOwnerID(access AccessScope) string {
	if access.IsAdmin {
		if filter := strings.TrimSpace(access.FilterID); filter != "" && filter != "all" {
			return filter
		}
	}
	return access.ViewerID
}

// safeChange mirrors operation-log.service safeChange: sensitive containers
// (credentials, keys, tokens) never carry material, only set/change markers.
func safeChange(field string, label string, before, after any) authsys.OperationLogChange {
	if isSensitiveChangeField(field) {
		entry := authsys.OperationLogChange{Field: field, Label: label, Sensitive: true}
		if before != nil && before != "" {
			entry.Before = "已设置"
		} else {
			entry.Before = "未设置"
		}
		if after != nil && after != "" {
			entry.After = "已变更"
		} else {
			entry.After = "未设置"
		}
		return entry
	}
	return authsys.OperationLogChange{
		Field: field, Label: label,
		Before: normalizeSafeValue(before), After: normalizeSafeValue(after),
	}
}

// safeCredentialsChange renders the create credentials change entry.
func safeCredentialsChange(value any) authsys.OperationLogChange {
	change := safeChange("credentials", "凭据", nil, value)
	if value == nil {
		change.After = "未设置"
	}
	return change
}

var sensitiveChangeContainers = map[string]bool{
	"credentials": true, "credential": true, "token": true, "key": true,
	"secret": true, "password": true, "apikey": true, "api_key": true,
	"apikeys": true, "api_keys": true, "accesstoken": true, "access_token": true,
}

func isSensitiveChangeField(field string) bool {
	return sensitiveChangeContainers[strings.TrimSpace(strings.ToLower(field))]
}

// normalizeSafeValue mirrors normalizeSafeValue: strings truncate at 200,
// structured values serialize truncated (the sink stores Before/After as text).
func normalizeSafeValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		if len(typed) > 200 {
			return typed[:200] + "..."
		}
		return typed
	case bool:
		if typed {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case float64:
		return strconv.FormatFloat(typed, 'g', -1, 64)
	default:
		encoded, err := json.Marshal(value)
		if err != nil {
			return ""
		}
		text := string(encoded)
		if len(text) > 500 {
			return text[:500]
		}
		return text
	}
}

func textString(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

// schedulableReadOnlyMessage 是 T91-3（B1-10 裁决）的显式 400 文案：
// schedulable 改为账户状态派生，创建/编辑请求体不再接受该键——显式拒绝而不是
// 静默忽略，避免调用方以为手动设置生效。
const schedulableReadOnlyMessage = "schedulable 由账户状态派生，不支持手动设置"

// createBody mirrors accountCreateSchema.strict(): the allowed key set plus
// per-field type contracts. Returns (input, message); a non-empty message
// rejects the payload with 400.
func createBody(body map[string]any) (CreateInput, string) {
	input := CreateInput{}
	// T91-3（B1-10）：schedulable 只读派生列，任何显式传入（含 null）都拒绝。
	if _, exists := body["schedulable"]; exists {
		return CreateInput{}, schedulableReadOnlyMessage
	}
	providerCode := strings.TrimSpace(textString(body["providerCode"]))
	if providerCode == "" {
		// 2026-12-02 账户去供应商化：管理面创建不再要求供应商，缺省落通用中转
		// 账户（vendor_code = generic）。公开 API / 导入仍要求显式 providerCode，
		// 不由本解析器放宽。
		providerCode = contracts.VendorGeneric
	}
	name := strings.TrimSpace(textString(body["name"]))
	if name == "" {
		return CreateInput{}, "账户参数无效"
	}
	for key := range body {
		switch key {
		case "providerCode", "name", "protocolFamily", "protocolFace", "protocols", "testProtocol",
			"baseUrl", "credentials",
			"supportedModels", "healthCheckModel", "modelMappings",
			"tags", "status", "skipInitialHealthCheck", "concurrencyLimit", "rpmLimit", "priority",
			"superPriorityEnabled", "fallbackEnabled", "proxyProfileId", "proxyPoolId",
			"groupId", "accountExpiresAt", "availabilitySchedule", "balanceQueryEnabled",
			"balanceQueryConfig", "temporaryUnavailableContinuousProbeEnabled",
			"backgroundProbeEnabled",
			"expeditedRecoveryEnabled", "notes",
			// 能力域契约：capabilityDomain（缺省 chat，创建后不可更改）与
			// cloneSourceId（可选克隆源账户）。
			"capabilityDomain", "cloneSourceId":
		default:
			return CreateInput{}, "账户参数无效"
		}
	}
	input.ProviderCode = providerCode
	input.Name = name
	// protocols（支持协议集合，仅 chat 域）：字符串数组，去重与词表校验在写链
	// 执行；键缺省 = 未提交（通用账户默认 chat_completions），显式空数组违反
	// 「至少 1 项」契约，直接 400（计划 §3）。
	if value, exists := body["protocols"]; exists && value != nil {
		items, ok := value.([]any)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		if len(items) == 0 {
			return CreateInput{}, "请选择至少一个支持协议"
		}
		for _, item := range items {
			text, ok := item.(string)
			if !ok {
				return CreateInput{}, "账户参数无效"
			}
			if trimmed := strings.ToLower(strings.TrimSpace(text)); trimmed != "" {
				input.Protocols = append(input.Protocols, trimmed)
			}
		}
		// 空串/纯空白项被忽略后仍为空同样违反「至少 1 项」，不得落回缺省协议。
		if len(input.Protocols) == 0 {
			return CreateInput{}, "请选择至少一个支持协议"
		}
	}
	// testProtocol（测试协议，仅 chat 域）：必须属于最终支持协议集合，写链校验。
	if value, exists := body["testProtocol"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		face := strings.ToLower(strings.TrimSpace(text))
		input.TestProtocol = &face
	}
	// protocolFamily（协议族单选）：openai/anthropic/gemini/media；空串由服务端
	// 按 vendor×domain 注册顺序取首个（公开面兼容）。协议与能力域共同解析唯一
	// preset，端点形态自动派生。
	if value, exists := body["protocolFamily"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		input.ProtocolFamily = strings.ToLower(strings.TrimSpace(text))
	}
	// protocolFace（账户协议，一个账户恰好一个协议）：小写化后交给创建解析链；
	// 缺省/空串 = 解析后 preset 的首个声明面（账户恒落单面，不存在「全部面」）。
	// 面→协议族映射、preset 唯一解析与声明面校验在写链内统一执行（无效面
	// 400「协议无效」）。
	if value, exists := body["protocolFace"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		face := strings.ToLower(strings.TrimSpace(text))
		input.ProtocolFace = &face
	}
	// baseUrl（唯一连接的上游版本根）：可编辑，缺省回退 preset 默认值。
	if value, exists := body["baseUrl"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		input.BaseURL = strings.TrimSpace(text)
	}
	// capabilityDomain（M2）：缺省 chat；显式值必须是四枚举之一，否则 400
	//「能力域无效」。
	if value, exists := body["capabilityDomain"]; exists && value != nil {
		text, ok := value.(string)
		if !ok || !accountscore.AccountCapabilityDomainSet[strings.TrimSpace(text)] {
			return CreateInput{}, "能力域无效"
		}
		input.CapabilityDomain = strings.TrimSpace(text)
	}
	// cloneSourceId（M2 克隆契约）：可选；非空时由路由层经 FindCloneContext
	// 加载源账户并断言目标域 = 源域。不携带或空串 = 普通新建。
	if value, exists := body["cloneSourceId"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			input.CloneSourceID = &trimmed
		}
	}
	if credentials, ok := body["credentials"].(map[string]any); ok {
		input.Credentials = Credentials(credentials)
	}
	if value, exists := body["supportedModels"]; exists && value != nil {
		items, err := normalizeSupportedModelItemsInput(value)
		if err != nil {
			return CreateInput{}, "账户参数无效"
		}
		if len(items) == 0 {
			return CreateInput{}, "账户参数无效"
		}
		input.SupportedModelItems = items
	}
	if value, exists := body["healthCheckModel"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		input.HealthCheckModel = &text
	}
	if value, exists := body["modelMappings"]; exists && value != nil {
		mappings, ok := value.([]any)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		for _, item := range mappings {
			object, ok := item.(map[string]any)
			if !ok {
				return CreateInput{}, "账户参数无效"
			}
			mapping, ok := normalizeModelMappingBody(object)
			if !ok {
				return CreateInput{}, "账户参数无效"
			}
			input.ModelMappings = append(input.ModelMappings, mapping)
		}
		if len(input.ModelMappings) > 500 {
			return CreateInput{}, "账户参数无效"
		}
	}
	if value, exists := body["tags"]; exists && value != nil {
		if _, ok := value.([]any); !ok {
			return CreateInput{}, "账户参数无效"
		}
		if raw, err := json.Marshal(value); err == nil {
			var tags []string
			_ = json.Unmarshal(raw, &tags)
			input.Tags = tags
		}
	}
	input.Status = AccountCreationStatusInput(body["status"])
	// 原始状态词直传（手动模式词表在写面按显式值判定，见 backgroundProbeEnabled
	// 解析块与 createInTx 的手动模式状态派生）。
	if raw, ok := body["status"].(string); ok {
		input.RawCreationStatus = strings.TrimSpace(raw)
	}
	if value, exists := body["concurrencyLimit"]; exists && value != nil {
		number, ok := value.(float64)
		if !ok || number != float64(int(number)) {
			return CreateInput{}, "账户参数无效"
		}
		limit := int(number)
		input.ConcurrencyLimit = &limit
	}
	// 每分钟请求上限（AI账户每分钟请求上限设计 §6.3）：整数且 >= 0，0 = 不限制；
	// 浮点/负数由写面按既有风格 400。
	if value, exists := body["rpmLimit"]; exists && value != nil {
		number, ok := value.(float64)
		if !ok || number != float64(int(number)) {
			return CreateInput{}, "账户参数无效"
		}
		limit := int(number)
		input.RPMLimit = &limit
	}
	if value, exists := body["priority"]; exists && value != nil {
		number, ok := value.(float64)
		if !ok || number != float64(int(number)) {
			return CreateInput{}, "账户参数无效"
		}
		priority := int(number)
		input.Priority = &priority
	}
	if value, exists := body["superPriorityEnabled"]; exists && value != nil {
		enabled, ok := value.(bool)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		input.SuperPriorityEnabled = &enabled
	}
	if value, exists := body["fallbackEnabled"]; exists && value != nil {
		enabled, ok := value.(bool)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		input.FallbackEnabled = &enabled
	}
	if value, exists := body["proxyProfileId"]; exists {
		if value == nil {
			input.ProxyProfileID = nil
		} else if text, ok := value.(string); ok {
			input.ProxyProfileID = &text
		} else {
			return CreateInput{}, "账户参数无效"
		}
	}
	// 代理池绑定（代理池设计 §8.3）：创建缺省/null = 无代理；与 proxyProfileId
	// 互斥的写入面校验在 createInTx 统一承载（400 proxy_target_conflict）。
	if value, exists := body["proxyPoolId"]; exists {
		if value == nil {
			input.ProxyPoolID = nil
		} else if text, ok := value.(string); ok {
			input.ProxyPoolID = &text
		} else {
			return CreateInput{}, "账户参数无效"
		}
	}
	if value, exists := body["groupId"]; exists {
		if value == nil {
			input.GroupID = nil
		} else if text, ok := value.(string); ok {
			input.GroupID = &text
		} else {
			return CreateInput{}, "账户参数无效"
		}
	}
	if value, exists := body["accountExpiresAt"]; exists {
		if value == nil {
			input.AccountExpiresAt = nil
		} else if text, ok := value.(string); ok {
			input.AccountExpiresAt = &text
		} else {
			return CreateInput{}, "账户参数无效"
		}
	}
	if value, exists := body["availabilitySchedule"]; exists {
		input.AvailabilitySchedule = value
	}
	// Balance query: the enable flag is a strict boolean, a present config is
	// normalized even when the query stays disabled (Node create route), and
	// the capability boundary mirrors validateAccountBalanceCapability.
	if value, exists := body["balanceQueryEnabled"]; exists {
		enabled, ok := value.(bool)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		input.BalanceQueryEnabled = enabled
	}
	if value, exists := body["balanceQueryConfig"]; exists {
		if value == nil {
			return CreateInput{}, "账户参数无效"
		}
		config, err := NormalizeAccountBalanceConfig(value)
		if err != nil {
			return CreateInput{}, err.Error()
		}
		raw, err := canonicalBalanceConfigJSON(config)
		if err != nil {
			return CreateInput{}, "账户参数无效"
		}
		input.BalanceQueryConfigCanonical = &raw
	}
	if input.BalanceQueryEnabled {
		enabled, err := ValidateAccountBalanceCapability(BalanceCapabilityInput{
			Credentials: input.Credentials,
		}, input.BalanceQueryEnabled)
		if err != nil {
			return CreateInput{}, err.Error()
		}
		input.BalanceQueryEnabled = enabled
		if input.BalanceQueryEnabled && input.BalanceQueryConfigCanonical == nil {
			return CreateInput{}, "开启上游余额查询时必须选择查询类型"
		}
	}
	if value, exists := body["temporaryUnavailableContinuousProbeEnabled"]; exists {
		enabled, ok := value.(bool)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		input.TemporaryUnavailableContinuousProbeEnabled = &enabled
	}
	// 后台自动探测总开关（总开关设计 §2/§4）：严格布尔；显式关闭时原始状态词
	// 必须在手动模式词表内（active/error/disabled），显式提交过程态按 400 拒绝
	// ——在哨兵归一化（AccountCreationStatusInput 把未知值折叠成 pending_test）
	// 之前用原始值判定。媒体域拒绝与程序化调用方兜底在写面 createInTx 统一承载。
	if value, exists := body["backgroundProbeEnabled"]; exists {
		enabled, ok := value.(bool)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		if !enabled {
			if raw, ok := body["status"].(string); ok && accountscore.ManualModeForbiddenStatuses[strings.TrimSpace(raw)] {
				return CreateInput{}, "手动模式账户只允许正常、异常或停用状态"
			}
		}
		input.BackgroundProbeEnabled = &enabled
	}
	// 特供快速恢复（设计 §8.1）：严格布尔；true 由创建事务内的名额校验把关，
	// clone-context 派生的创建体不含该键，克隆副本恒为未标记。
	if value, exists := body["expeditedRecoveryEnabled"]; exists {
		enabled, ok := value.(bool)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		input.ExpeditedRecoveryEnabled = &enabled
	}
	if value, exists := body["notes"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return CreateInput{}, "账户参数无效"
		}
		input.Notes = &text
	}
	return input, ""
}

// patchBody mirrors accountUpdateSchema.strict() for the basic editable field
// set. expectedConfigRevision is required (integer >= 1).
func patchBody(body map[string]any) (PatchInput, string) {
	input := PatchInput{}
	// T91-3（B1-10）：schedulable 由账户状态派生，编辑请求体不再接受该键。
	if _, exists := body["schedulable"]; exists {
		return PatchInput{}, schedulableReadOnlyMessage
	}
	for key := range body {
		switch key {
		case "expectedConfigRevision", "name", "notes", "status", "concurrencyLimit", "rpmLimit",
			"priority", "superPriorityEnabled", "fallbackEnabled",
			"credentials", "credentialsPatch", "supportedModels", "healthCheckModel",
			"baseUrl", "modelMappings", "tags", "accountExpiresAt",
			"availabilitySchedule", "clearFailureState", "proxyProfileId", "proxyPoolId", "groupId",
			"balanceQueryEnabled", "balanceQueryConfig",
			"temporaryUnavailableContinuousProbeEnabled", "backgroundProbeEnabled", "expeditedRecoveryEnabled",
			// 域不可变校验入参（携带即校验，≠ 行现值拒绝）。
			"capabilityDomain",
			// 协议编辑：protocols 整替换支持协议集合，testProtocol 改测试协议；
			// protocolFamily 仅保留为旧调用方的回显校验键（≠ 行现值拒绝）。
			"protocolFamily", "protocols", "testProtocol":
		default:
			return PatchInput{}, "账户更新参数无效"
		}
	}
	revision, ok := body["expectedConfigRevision"].(float64)
	if !ok || revision != float64(int64(revision)) || revision < 1 {
		return PatchInput{}, "账户配置版本无效"
	}
	input.ExpectedConfigRevision = int64(revision)
	if value, exists := body["name"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		input.Name = &text
	}
	if value, exists := body["notes"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		input.Notes = &text
	}
	if value, exists := body["status"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		input.Status = &text
	}
	if value, exists := body["concurrencyLimit"]; exists && value != nil {
		number, ok := value.(float64)
		if !ok || number != float64(int(number)) {
			return PatchInput{}, "账户更新参数无效"
		}
		limit := int(number)
		input.ConcurrencyLimit = &limit
	}
	// 每分钟请求上限（AI账户每分钟请求上限设计 §6.3）：整数且 >= 0，0 = 不限制。
	if value, exists := body["rpmLimit"]; exists && value != nil {
		number, ok := value.(float64)
		if !ok || number != float64(int(number)) {
			return PatchInput{}, "账户更新参数无效"
		}
		limit := int(number)
		input.RPMLimit = &limit
	}
	if value, exists := body["priority"]; exists && value != nil {
		number, ok := value.(float64)
		if !ok || number != float64(int(number)) {
			return PatchInput{}, "账户更新参数无效"
		}
		priority := int(number)
		input.Priority = &priority
	}
	if value, exists := body["superPriorityEnabled"]; exists && value != nil {
		enabled, ok := value.(bool)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		input.SuperPriorityEnabled = &enabled
	}
	if value, exists := body["fallbackEnabled"]; exists && value != nil {
		enabled, ok := value.(bool)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		input.FallbackEnabled = &enabled
	}
	if value, exists := body["credentials"]; exists && value != nil {
		credentials, ok := value.(map[string]any)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		if _, conflict := body["credentialsPatch"]; conflict {
			return PatchInput{}, "credentials 与 credentialsPatch 不能同时提交"
		}
		input.Credentials = Credentials(credentials)
		input.CredentialsPresent = true
	}
	if value, exists := body["credentialsPatch"]; exists && value != nil {
		credentials, ok := value.(map[string]any)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		input.Credentials = Credentials(credentials)
		input.CredentialsPresent = true
		// BUG-0175 D-164: null patch keys delete fields (applyAccountCredentialsPatch).
		input.CredentialsPatch = true
	}
	if value, exists := body["supportedModels"]; exists && value != nil {
		items, err := normalizeSupportedModelItemsInput(value)
		if err != nil {
			return PatchInput{}, "账户更新参数无效"
		}
		if len(items) == 0 {
			return PatchInput{}, "账户更新参数无效"
		}
		input.SupportedModelItems = items
		input.SupportedModelsPresent = true
	}
	if value, exists := body["healthCheckModel"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		input.HealthCheckModel = &text
	}
	// Base URL 是协议不可变前提下唯一可编辑的连接字段。
	if value, exists := body["baseUrl"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		input.BaseURL = &text
	}
	// 协议族编辑只读：携带即与行现值比较，不一致由补丁事务拒绝。
	if value, exists := body["protocolFamily"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		trimmed := strings.ToLower(strings.TrimSpace(text))
		input.ProtocolFamily = &trimmed
		input.ProtocolFamilyPresent = true
	}
	// protocols（支持协议整替换，仅 chat 域）：字符串数组；空数组是显式提交
	// （写链 400「请选择至少一个支持协议」）。protocolFace 旧键在 PATCH 不接受。
	if value, exists := body["protocols"]; exists {
		input.ProtocolsPresent = true
		if value != nil {
			items, ok := value.([]any)
			if !ok {
				return PatchInput{}, "账户更新参数无效"
			}
			for _, item := range items {
				text, ok := item.(string)
				if !ok {
					return PatchInput{}, "账户更新参数无效"
				}
				if trimmed := strings.ToLower(strings.TrimSpace(text)); trimmed != "" {
					input.Protocols = append(input.Protocols, trimmed)
				}
			}
		}
	}
	if value, exists := body["testProtocol"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		trimmed := strings.ToLower(strings.TrimSpace(text))
		input.TestProtocol = &trimmed
	}
	if value, exists := body["tags"]; exists && value != nil {
		if _, ok := value.([]any); !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		if raw, err := json.Marshal(value); err == nil {
			var tags []string
			_ = json.Unmarshal(raw, &tags)
			input.Tags = tags
		}
		input.TagsPresent = true
	}
	if value, exists := body["accountExpiresAt"]; exists {
		input.AccountExpiresAtPresent = true
		if value != nil {
			if text, ok := value.(string); ok {
				input.AccountExpiresAt = &text
			} else {
				return PatchInput{}, "账户更新参数无效"
			}
		}
	}
	if value, exists := body["availabilitySchedule"]; exists {
		input.AvailabilitySchedulePresent = true
		input.AvailabilitySchedule = value
	}
	// modelMappings mirrors accountUpdateSchema (same strict mapping schema as
	// the create body).
	if value, exists := body["modelMappings"]; exists && value != nil {
		mappings, ok := value.([]any)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		for _, item := range mappings {
			object, ok := item.(map[string]any)
			if !ok {
				return PatchInput{}, "账户更新参数无效"
			}
			mapping, ok := normalizeModelMappingBody(object)
			if !ok {
				return PatchInput{}, "账户更新参数无效"
			}
			input.ModelMappings = append(input.ModelMappings, mapping)
		}
		if len(input.ModelMappings) > 500 {
			return PatchInput{}, "账户更新参数无效"
		}
		input.ModelMappingsPresent = true
	}
	if value, exists := body["proxyProfileId"]; exists {
		input.ProxyProfileIDPresent = true
		if value != nil {
			if text, ok := value.(string); ok {
				input.ProxyProfileID = &text
			} else {
				return PatchInput{}, "账户更新参数无效"
			}
		}
	}
	// 代理池绑定（代理池设计 §8.3）：PATCH 缺省 = 不修改、null = 清除（含
	// 与 proxyProfileId:null 同时提交的解除绑定）。互斥（同时非空 400
	// proxy_target_conflict）由补丁事务统一承载。
	if value, exists := body["proxyPoolId"]; exists {
		input.ProxyPoolIDPresent = true
		if value != nil {
			if text, ok := value.(string); ok {
				input.ProxyPoolID = &text
			} else {
				return PatchInput{}, "账户更新参数无效"
			}
		}
	}
	if value, exists := body["groupId"]; exists {
		input.GroupIDPresent = true
		if value == nil {
			return PatchInput{}, "账户分组不能为空"
		}
		text, ok := value.(string)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		input.GroupID = &text
	}
	// Balance fields: the enable flag is a strict boolean and a present config
	// is normalized up front (Node PATCH route order).
	if value, exists := body["balanceQueryEnabled"]; exists {
		enabled, ok := value.(bool)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		input.BalanceQueryEnabled = &enabled
	}
	if value, exists := body["balanceQueryConfig"]; exists {
		if value == nil {
			return PatchInput{}, "账户更新参数无效"
		}
		config, err := NormalizeAccountBalanceConfig(value)
		if err != nil {
			return PatchInput{}, err.Error()
		}
		raw, err := canonicalBalanceConfigJSON(config)
		if err != nil {
			return PatchInput{}, "账户更新参数无效"
		}
		input.BalanceQueryConfigCanonical = &raw
		input.BalanceQueryConfigPresent = true
	}
	if value, exists := body["temporaryUnavailableContinuousProbeEnabled"]; exists {
		enabled, ok := value.(bool)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		input.TemporaryUnavailableContinuousProbeEnabled = &enabled
	}
	// 后台自动探测总开关（总开关设计 §2）：严格布尔；实例跟随来源、媒体域
	// 幂等忽略、翻转状态归一化在写面 Patch 内统一承载（行内现值参与判定），
	// 路由层只做类型门。
	if value, exists := body["backgroundProbeEnabled"]; exists {
		enabled, ok := value.(bool)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		input.BackgroundProbeEnabled = &enabled
	}
	// 特供快速恢复（设计 §8.1）：严格布尔；false→true 的翻转在补丁事务内做
	// 名额校验（§9），置 false 与幂等 true 不校验。
	if value, exists := body["expeditedRecoveryEnabled"]; exists {
		enabled, ok := value.(bool)
		if !ok {
			return PatchInput{}, "账户更新参数无效"
		}
		input.ExpeditedRecoveryEnabled = &enabled
	}
	if value, exists := body["clearFailureState"]; exists && value != nil {
		if enabled, ok := value.(bool); ok {
			input.ClearFailureState = enabled
		}
	}
	// capabilityDomain（M2 域不可变）：携带即 presence；字符串取裁剪值，
	// null 视为携带 nil（≠ 任何行现值，必被拒绝），其他类型按参数无效。
	if value, exists := body["capabilityDomain"]; exists {
		input.CapabilityDomainPresent = true
		if value != nil {
			text, ok := value.(string)
			if !ok {
				return PatchInput{}, "账户更新参数无效"
			}
			input.CapabilityDomain = &text
		}
	}
	return input, ""
}

// tagsPatchBody mirrors accountTagsUpdateSchema.strict().
func tagsPatchBody(body map[string]any) (PatchInput, string) {
	input := PatchInput{}
	for key := range body {
		switch key {
		case "tags", "expectedConfigRevision":
		default:
			return PatchInput{}, "账户标签参数无效"
		}
	}
	revision, ok := body["expectedConfigRevision"].(float64)
	if !ok || revision != float64(int64(revision)) || revision < 1 {
		return PatchInput{}, "账户标签参数无效"
	}
	input.ExpectedConfigRevision = int64(revision)
	rawTags, ok := body["tags"].([]any)
	if !ok {
		return PatchInput{}, "账户标签参数无效"
	}
	if len(rawTags) > maxTagsPerAccount {
		return PatchInput{}, "单个账户最多配置 24 个标签"
	}
	if raw, err := json.Marshal(rawTags); err == nil {
		var tags []string
		_ = json.Unmarshal(raw, &tags)
		input.Tags = tags
	}
	input.TagsPresent = true
	return input, ""
}

// lockBody mirrors accountLockSchema.strict().
func lockBody(body map[string]any) (SetLockInput, string) {
	input := SetLockInput{}
	for key := range body {
		switch key {
		case "expectedConfigRevision", "lockDeathTimeoutSeconds", "lockRetryIntervalSeconds":
		default:
			return SetLockInput{}, "锁死参数无效"
		}
	}
	revision, ok := body["expectedConfigRevision"].(float64)
	if !ok || revision != float64(int64(revision)) || revision < 1 {
		return SetLockInput{}, "锁死参数无效"
	}
	input.ExpectedConfigRevision = int64(revision)
	if value, exists := body["lockDeathTimeoutSeconds"]; exists && value != nil {
		number, ok := value.(float64)
		if !ok || number != float64(int(number)) {
			return SetLockInput{}, "锁死死亡窗口必须是 30..3600 的整数"
		}
		timeout := int(number)
		input.LockDeathTimeoutSeconds = &timeout
	}
	if value, exists := body["lockRetryIntervalSeconds"]; exists && value != nil {
		number, ok := value.(float64)
		if !ok || number != float64(int(number)) {
			return SetLockInput{}, "锁死重试间隔必须是 5..30 的整数"
		}
		interval := int(number)
		input.LockRetryIntervalSeconds = &interval
	}
	return input, ""
}

// parseSortQuery mirrors parseAccountListSort: "field:order" pairs; unknown
// entries are dropped.
func parseSortQuery(values []string) []ListSort {
	sorts := []ListSort{}
	for _, value := range values {
		for _, item := range strings.Split(value, ",") {
			text := strings.TrimSpace(item)
			if text == "" {
				continue
			}
			parts := strings.Split(text, ":")
			if len(parts) != 2 {
				continue
			}
			field := strings.TrimSpace(parts[0])
			order := strings.TrimSpace(parts[1])
			if order != "asc" && order != "desc" {
				continue
			}
			sorts = append(sorts, ListSort{Field: field, Order: order})
		}
	}
	return sorts
}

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

// statusQueryValue mirrors statusQueryValue: comma separated, 'all' dropped,
// deduplicated, rejoined.
func statusQueryValue(value string) string {
	statuses := accountStatusFilterValues(value)
	if len(statuses) == 0 {
		return ""
	}
	return strings.Join(statuses, ",")
}

func schedulableQueryValue(value string) string {
	text := strings.TrimSpace(value)
	switch text {
	// 2026-11-07 裁决（时间计划闸门与账户状态解耦设计 §5.4 修正）：非时间段
	// 不再设独立筛选值，out_of_window 退役；可调度筛选（enabled）包含时段外
	// 行，传入 out_of_window 走 default 归一为 ""（→ all）。
	case "all", "enabled", "disabled", "cooling":
		return text
	default:
		return ""
	}
}

// optionLimitValue mirrors optionLimitValue: 1..50, default 50.
func optionLimitValue(raw string) int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return maxAccountOptionPageSize
	}
	value, err := parseInteger(trimmed)
	if err != nil {
		return maxAccountOptionPageSize
	}
	return minInt(maxAccountOptionPageSize, maxInt(1, value))
}

// integerQueryValue mirrors integerQueryValue: blank or non-integer text
// counts as absent (0).
func integerQueryValue(raw string) int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0
	}
	value, err := parseInteger(trimmed)
	if err != nil {
		return 0
	}
	return value
}

func parseInteger(raw string) (int, error) {
	value := 0
	negative := false
	for index, char := range raw {
		if index == 0 && char == '-' {
			negative = true
			continue
		}
		if char < '0' || char > '9' {
			return 0, errors.New("not an integer")
		}
		value = value*10 + int(char-'0')
	}
	if negative {
		value = -value
	}
	return value, nil
}
