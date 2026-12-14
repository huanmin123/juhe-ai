package systemteams

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authz"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// Deps bundles the system-teams slice collaborators.
type Deps struct {
	Store *Store
	Sink  authsys.OperationLogSink
	Auth  *authsys.Deps
}

func parseIntOr(raw string, fallback int) int {
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 {
		return fallback
	}
	return value
}

func scopeFor(r *http.Request, auth *authsys.AuthContext, selfOnly bool) AccessScope {
	if selfOnly || !authsys.IsAdminRole(auth.Role) {
		return AccessScope{ViewerID: auth.SystemAccountID}
	}
	filter := strings.TrimSpace(r.URL.Query().Get("systemAccountId"))
	if filter == "all" {
		filter = ""
	}
	return AccessScope{ViewerID: auth.SystemAccountID, IsAdmin: true, FilterID: filter}
}

// canonicalExpectedUpdatedAt mirrors the rfc3339InstantSchema('团队版本格式不正确')
// route contract (system-teams.routes.ts:42): trim, require a Z/offset
// instant, pass the canonical UTC form downstream (C10).
func canonicalExpectedUpdatedAt(raw string) (string, bool) {
	return CanonicalizeInstant(raw)
}

// Mount wires both prefixes (my-teams self scope; system-teams admin).
func (d *Deps) Mount(k *kernel.Kernel) {
	prefix := "/__aisys__/api"
	k.Register("GET "+prefix+"/my-teams", d.RequireSelf(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.list(w, r, true)
	})))
	k.Register("GET "+prefix+"/my-teams/{id}", d.RequireSelf(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.find(w, r, true)
	})))
	k.Register("GET "+prefix+"/my-teams/{id}/members", d.RequireSelf(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.members(w, r, true)
	})))
	// 解散团队（revision 33 §5.4）：owner 专属动作，无管理面端点。
	k.Register("POST "+prefix+"/my-teams/{id}/dissolve", d.RequireSelf(http.HandlerFunc(d.dissolve)))

	k.Register("GET "+prefix+"/system-teams", d.RequireAdminAuthz(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.list(w, r, false)
	})))
	k.Register("GET "+prefix+"/system-teams/{id}", d.RequireAdminAuthz(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.find(w, r, false)
	})))
	k.Register("GET "+prefix+"/system-teams/{id}/members", d.RequireAdminAuthz(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.members(w, r, false)
	})))
	k.Register("POST "+prefix+"/system-teams", d.RequireAdmin(
		kernel.MutationGuardMiddleware(kernel.MutationGuardOptions{
			OperationKey: "system_teams.create",
			Scope: func(r *http.Request) (any, error) {
				return strings.TrimSpace(r.URL.Query().Get("systemAccountId")), nil
			},
			Fingerprint: func(r *http.Request) (any, error) {
				return map[string]any{
					"owner":       strings.TrimSpace(r.URL.Query().Get("systemAccountId")),
					"name":        kernel.TextField(kernel.BodyField(r, "name")),
					"description": kernel.TextField(kernel.BodyField(r, "description")),
					"status":      orText(kernel.TextField(kernel.BodyField(r, "status")), "active"),
				}, nil
			},
		})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			d.create(w, r)
		})),
	))
	k.Register("PATCH "+prefix+"/system-teams/{id}", d.RequireAdminAuthz(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.patch(w, r)
	})))
	k.Register("POST "+prefix+"/system-teams/{id}/members", d.RequireAdmin(
		kernel.MutationGuardMiddleware(kernel.MutationGuardOptions{
			OperationKey: "system_teams.add_members",
			Scope: func(r *http.Request) (any, error) {
				return strings.TrimSpace(r.URL.Query().Get("systemAccountId")), nil
			},
			Fingerprint: func(r *http.Request) (any, error) {
				return map[string]any{
					"teamId":            r.PathValue("id"),
					"memberIds":         kernel.SortedTextValues(kernel.BodyField(r, "systemAccountIds")),
					"expectedUpdatedAt": kernel.TextField(kernel.BodyField(r, "expectedUpdatedAt")),
				}, nil
			},
		})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			d.addMembers(w, r)
		})),
	))
	k.Register("DELETE "+prefix+"/system-teams/{id}/members/{memberId}", d.RequireAdmin(
		kernel.MutationGuardMiddleware(kernel.MutationGuardOptions{
			OperationKey: "system_teams.remove_member",
			Scope: func(r *http.Request) (any, error) {
				return strings.TrimSpace(r.URL.Query().Get("systemAccountId")), nil
			},
			Fingerprint: func(r *http.Request) (any, error) {
				return map[string]any{
					"teamId":            r.PathValue("id"),
					"memberId":          r.PathValue("memberId"),
					"expectedUpdatedAt": kernel.TextField(kernel.BodyField(r, "expectedUpdatedAt")),
				}, nil
			},
		})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			d.removeMember(w, r)
		})),
	))
}

// RequireAdminAuthz combines session + admin (delegated to authsys).
func (d *Deps) RequireAdminAuthz(next http.Handler) http.Handler {
	return d.Auth.RequireAdmin(next)
}

// RequireAdmin delegates to authsys (alias used by guard mounts).
func (d *Deps) RequireAdmin(next http.Handler) http.Handler {
	return d.Auth.RequireAdmin(next)
}

func orText(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// RequireSelf wraps session + self enforcement.
func (d *Deps) RequireSelf(next http.Handler) http.Handler {
	return d.Auth.RequireSession(true)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth := authsys.AuthContextFrom(r); auth == nil {
			kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
			return
		}
		next.ServeHTTP(w, r)
	}))
}

func (d *Deps) list(w http.ResponseWriter, r *http.Request, selfOnly bool) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	access := scopeFor(r, auth, selfOnly)
	page := parseIntOr(r.URL.Query().Get("page"), 1)
	pageSize := parseIntOr(r.URL.Query().Get("pageSize"), 20)
	// Metadata mirrors the store-normalized values (groups ListPage pattern):
	// echoing the raw query let pageSize=1000 report itself verbatim.
	page, pageSize = normalizeListWindow(page, pageSize)
	items, hasMore, err := d.Store.ListPage(r.Context(), access, page, pageSize, strings.TrimSpace(r.URL.Query().Get("keyword")))
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	total := (page-1)*pageSize + len(items)
	if hasMore {
		total++
	}
	kernel.WriteOK(w, map[string]any{
		"items": items, "total": total, "hasMore": hasMore, "page": page, "pageSize": pageSize,
	}, "")
}

func (d *Deps) find(w http.ResponseWriter, r *http.Request, selfOnly bool) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	detail, err := d.Store.FindDetail(r.Context(), r.PathValue("id"), scopeFor(r, auth, selfOnly))
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	if detail == nil {
		kernel.WriteError(w, http.StatusNotFound, "团队不存在")
		return
	}
	kernel.WriteOK(w, detail, "")
}

func (d *Deps) members(w http.ResponseWriter, r *http.Request, selfOnly bool) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	page := parseIntOr(r.URL.Query().Get("page"), 1)
	pageSize := parseIntOr(r.URL.Query().Get("pageSize"), 20)
	result, err := d.Store.ListMembers(r.Context(), r.PathValue("id"), scopeFor(r, auth, selfOnly), page, pageSize)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	if result == nil {
		kernel.WriteError(w, http.StatusNotFound, "团队不存在")
		return
	}
	kernel.WriteOK(w, result, "")
}

func (d *Deps) create(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var body struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
		Status      *string `json:"status"`
	}
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	item, err := d.Store.Create(r.Context(), valueOr(body.Name), body.Description, body.Status, auth.SystemAccountID)
	if err != nil {
		var validation *ValidationError
		if errorsAs(err, &validation) {
			kernel.WriteBadRequest(w, validation.Message)
			return
		}
		kernel.WriteBadRequest(w, "创建团队失败")
		return
	}
	if d.Sink != nil {
		d.Sink.Record(authsys.OperationLogEntry{
			ActorSystemAccountID: auth.SystemAccountID, ActorUsername: auth.Username,
			ActorDisplayName: auth.DisplayName, ActorRole: auth.Role,
			OperationScopeSystemAccountID: auth.SystemAccountID, Mode: "admin",
			Module: "system_teams", Action: "create", OperationKey: "system_teams.create",
			ResourceType: "system_team", ResourceID: item.ID, ResourceName: item.Name,
			Summary: "创建系统团队：" + item.Name,
			Changes: []authsys.OperationLogChange{
				{Field: "name", Label: "团队名称", After: item.Name},
				{Field: "status", Label: "状态", After: item.Status},
			},
		}, r)
	}
	writeCreatedWithEnvelope(w, item)
}

// writeCreatedWithEnvelope mirrors res.status(201).json(ok({...})) and the
// delegated route family helper: headers must be set before WriteHeader, or
// the 201 loses its Content-Type (WriteOK would set it too late).
func writeCreatedWithEnvelope(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

// writeMutationError surfaces Node's route-catch contract
// (system-teams.routes.ts:334-336 etc.): the thrown error message wins — the
// Go equivalents are ValidationError and authz.Fail — with the verbatim
// fallback for driver-level errors.
func writeMutationError(w http.ResponseWriter, err error, fallback string) {
	var validation *ValidationError
	if errorsAs(err, &validation) {
		kernel.WriteBadRequest(w, validation.Message)
		return
	}
	var fail *authz.Fail
	if errors.As(err, &fail) {
		kernel.WriteBadRequest(w, fail.Message)
		return
	}
	kernel.WriteBadRequest(w, fallback)
}

func (d *Deps) patch(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var body struct {
		Name              *string    `json:"name"`
		Description       JSONString `json:"description"`
		Status            *string    `json:"status"`
		ExpectedUpdatedAt string     `json:"expectedUpdatedAt"`
	}
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	expectedUpdatedAt, ok := canonicalExpectedUpdatedAt(body.ExpectedUpdatedAt)
	if !ok {
		kernel.WriteBadRequest(w, "团队版本格式不正确")
		return
	}
	if body.Name == nil && !body.Description.Present && body.Status == nil {
		kernel.WriteBadRequest(w, "请至少提交一个团队变更字段")
		return
	}
	outcome, err := d.Store.Patch(r.Context(), r.PathValue("id"), PatchInput{
		Name: body.Name, Description: body.Description, Status: body.Status,
		ExpectedUpdatedAt: expectedUpdatedAt,
	}, scopeFor(r, auth, false))
	if err != nil {
		writeMutationError(w, err, "更新团队失败")
		return
	}
	switch outcome.Status {
	case "not_found":
		kernel.WriteError(w, http.StatusNotFound, "团队不存在")
		return
	case "conflict":
		kernel.WriteJSON(w, http.StatusConflict, map[string]string{"message": "团队已被其他操作更新，请刷新后重试"})
		return
	}
	if d.Sink != nil && outcome.Status == "updated" {
		d.Sink.Record(authsys.OperationLogEntry{
			ActorSystemAccountID: auth.SystemAccountID, ActorRole: auth.Role,
			Mode: "admin", Module: "system_teams", Action: "update",
			OperationKey: "system_teams.update", ResourceType: "system_team",
			ResourceID: r.PathValue("id"), ResourceName: outcome.Name,
			Summary: "更新系统团队",
		}, r)
	}
	// Node :333 res.json(ok(outcome.result)) — {id, changedFields, rowPatch,
	// updatedAt} (C3).
	kernel.WriteOK(w, outcome.Result, "")
}

func (d *Deps) addMembers(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var body struct {
		SystemAccountIDs  []string `json:"systemAccountIds"`
		ExpectedUpdatedAt string   `json:"expectedUpdatedAt"`
	}
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	// teamMembersSchema (system-teams.routes.ts:53-56): min/max batch and the
	// version instant are schema-level 400s.
	if len(body.SystemAccountIDs) < 1 {
		kernel.WriteBadRequest(w, "请至少选择一个团队成员")
		return
	}
	if len(body.SystemAccountIDs) > MaxMemberBatchSize {
		kernel.WriteBadRequest(w, "单次最多添加 20 个团队成员")
		return
	}
	expectedUpdatedAt, ok := canonicalExpectedUpdatedAt(body.ExpectedUpdatedAt)
	if !ok {
		kernel.WriteBadRequest(w, "团队版本格式不正确")
		return
	}
	outcome, err := d.Store.AddMembers(r.Context(), r.PathValue("id"), body.SystemAccountIDs,
		expectedUpdatedAt, scopeFor(r, auth, false))
	if err != nil {
		writeMutationError(w, err, "添加团队成员失败")
		return
	}
	switch outcome.Status {
	case "not_found":
		kernel.WriteError(w, http.StatusNotFound, "团队不存在或已停用")
		return
	case "conflict":
		kernel.WriteJSON(w, http.StatusConflict, map[string]string{"message": "团队已被其他操作更新，请刷新后重试"})
		return
	}
	if d.Sink != nil && outcome.Status == "updated" && outcome.Result != nil {
		names := []string{}
		for _, member := range outcome.Result.AddedMembers {
			if member.SystemAccountName != nil && *member.SystemAccountName != "" {
				names = append(names, *member.SystemAccountName)
			}
		}
		d.Sink.Record(authsys.OperationLogEntry{
			ActorSystemAccountID: auth.SystemAccountID, ActorRole: auth.Role,
			Mode: "admin", Module: "system_teams", Action: "add_members",
			OperationKey: "system_teams.add_members", ResourceType: "system_team",
			ResourceID: r.PathValue("id"), ResourceName: outcome.Name,
			Summary: "添加团队成员", Changes: []authsys.OperationLogChange{
				{Field: "members", Label: "新增成员", After: strings.Join(names, "、")},
			},
		}, r)
	}
	// Node :399 res.json(ok(outcome.result)) — {id, memberCount, updatedAt,
	// addedMembers} (C3).
	kernel.WriteOK(w, outcome.Result, "")
}

func (d *Deps) removeMember(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var body struct {
		ExpectedUpdatedAt string `json:"expectedUpdatedAt"`
	}
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	expectedUpdatedAt, ok := canonicalExpectedUpdatedAt(body.ExpectedUpdatedAt)
	if !ok {
		kernel.WriteBadRequest(w, "团队版本格式不正确")
		return
	}
	outcome, change, err := d.Store.RemoveMember(r.Context(), r.PathValue("id"), r.PathValue("memberId"),
		expectedUpdatedAt, scopeFor(r, auth, false))
	if err != nil {
		writeMutationError(w, err, "移除团队成员失败")
		return
	}
	switch outcome.Status {
	case "not_found":
		kernel.WriteError(w, http.StatusNotFound, "团队成员不存在")
		return
	case "conflict":
		kernel.WriteJSON(w, http.StatusConflict, map[string]string{"message": "团队已被其他操作更新，请刷新后重试"})
		return
	}
	if d.Sink != nil && change != nil {
		d.Sink.Record(authsys.OperationLogEntry{
			ActorSystemAccountID: auth.SystemAccountID, ActorRole: auth.Role,
			Mode: "admin", Module: "system_teams", Action: "remove_member",
			OperationKey: "system_teams.remove_member", ResourceType: "system_team",
			ResourceID: r.PathValue("id"), ResourceName: outcome.Name,
			Summary: "移除团队成员",
			Changes: []authsys.OperationLogChange{
				{Field: "member", Label: "移除成员", Before: change.TargetName},
			},
		}, r)
	}
	// Node :465 res.json(ok(outcome.result)) — {id, memberCount, updatedAt,
	// removedMemberId} (C3).
	kernel.WriteOK(w, outcome.Result, "")
}

// dissolve 服务 POST /my-teams/{id}/dissolve（§5.4）：不存在 404、非 owner
// （created_by）403、已 dissolved 幂等 200 no-op、成功 200。
func (d *Deps) dissolve(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	outcome, err := d.Store.DissolveTeam(r.Context(), r.PathValue("id"), auth.SystemAccountID)
	if err != nil {
		writeMutationError(w, err, "解散团队失败")
		return
	}
	switch outcome.Status {
	case "not_found":
		kernel.WriteError(w, http.StatusNotFound, "团队不存在")
		return
	case "forbidden":
		kernel.WriteError(w, http.StatusForbidden, "只有团队创建者可以解散团队")
		return
	}
	if d.Sink != nil && outcome.Status == "dissolved" {
		d.Sink.Record(authsys.OperationLogEntry{
			ActorSystemAccountID: auth.SystemAccountID, ActorUsername: auth.Username,
			ActorDisplayName: auth.DisplayName, ActorRole: auth.Role,
			OperationScopeSystemAccountID: auth.SystemAccountID, Mode: "self",
			Module: "system_teams", Action: "dissolve", OperationKey: "system_teams.dissolve",
			ResourceType: "system_team", ResourceID: r.PathValue("id"), ResourceName: outcome.Name,
			Summary: "解散系统团队（团队授权已强制回收）",
			Changes: []authsys.OperationLogChange{
				{Field: "status", Label: "团队状态", After: outcome.Result.Status},
			},
		}, r)
	}
	kernel.WriteOK(w, outcome.Result, "")
}

func valueOr(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func errorsAs(err error, target **ValidationError) bool {
	if validation, ok := err.(*ValidationError); ok {
		*target = validation
		return true
	}
	return false
}
