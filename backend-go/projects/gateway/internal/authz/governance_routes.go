// Recipient claim HTTP surface: the simplified send-and-claim model.
package authz

import (
	"errors"
	"net/http"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

func writeGovernanceError(r *http.Request, w http.ResponseWriter, err error) {
	var fail *Fail
	if errorsAsFail(err, &fail) {
		status := http.StatusBadRequest
		switch fail.Code {
		case "grantee_not_found", "team_not_found":
			status = http.StatusNotFound
		case "offer_already_active", "state_conflict",
			"no_restorable_source", "resource_changed":
			status = http.StatusConflict
		}
		if fail.Code != "" {
			kernel.WriteJSON(w, status, map[string]any{"code": fail.Code, "message": fail.Message})
			return
		}
		kernel.WriteError(w, status, fail.Message)
		return
	}
	var conflict *Conflict
	if errorsAsConflict(err, &conflict) {
		kernel.WriteError(w, http.StatusConflict, conflict.Error())
		return
	}
	if errors.Is(err, errNoRestorable) {
		kernel.WriteJSON(w, http.StatusConflict, map[string]any{"code": "no_restorable_source", "message": errNoRestorable.Message})
		return
	}
	kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "授权操作失败", err)
}

func (d *Deps) writeData(w http.ResponseWriter, data any) {
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"data": data})
}

func (d *Deps) mountGovernanceRoutes(k *kernel.Kernel, prefix string) {
	self := func(handler http.HandlerFunc) http.Handler { return d.RequireSelf(handler) }
	admin := func(handler http.HandlerFunc) http.Handler { return d.RequireAdminAuthz(handler) }

	k.Register("GET "+prefix+"/my-authorizations/inbox-summary", self(d.inboxSummary))

	k.Register("POST "+prefix+"/my-authorization-sources/{sourceId}/accept", self(d.acceptSource))
	k.Register("POST "+prefix+"/my-authorization-sources/{sourceId}/change-group", self(d.changeSourceGroup))
	k.Register("POST "+prefix+"/my-authorization-sources/{sourceId}/decline", self(d.declineSource))
	k.Register("POST "+prefix+"/my-authorization-sources/{sourceId}/pause", self(d.pauseSource))
	k.Register("POST "+prefix+"/my-authorization-sources/{sourceId}/resume", self(d.resumeSource))

	k.Register("POST "+prefix+"/my-authorizations/{id}/pause", self(d.pauseOffer))
	k.Register("POST "+prefix+"/my-authorizations/{id}/resume", self(d.resumeOffer))
	k.Register("POST "+prefix+"/my-authorizations/{id}/extend", self(d.extendOffer))

	k.Register("POST "+prefix+"/authorizations/{id}/pause", admin(d.adminPauseOffer))
	k.Register("POST "+prefix+"/authorizations/{id}/resume", admin(d.adminResumeOffer))
	k.Register("POST "+prefix+"/authorizations/{id}/extend", admin(d.adminExtendOffer))
}

func nowISO(store *Store) string { return formatTime(store.now().UTC()) }

func (d *Deps) inboxSummary(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	summary, err := d.Store.InboxSummary(r.Context(), auth.SystemAccountID, nowISO(d.Store))
	if err != nil {
		writeGovernanceError(r, w, err)
		return
	}
	d.writeData(w, summary)
}

func (d *Deps) acceptSource(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	var body struct {
		TargetGroupID *string `json:"targetGroupId"`
	}
	if !decodeStrictJSON(w, r, &body, map[string]bool{"targetGroupId": true}) {
		return
	}
	input := AcceptInput{}
	if body.TargetGroupID != nil {
		input.TargetGroupID = strings.TrimSpace(*body.TargetGroupID)
	}
	result, err := d.Store.AcceptSource(r.Context(), auth.SystemAccountID, r.PathValue("sourceId"), input, nowISO(d.Store))
	if err != nil {
		writeGovernanceError(r, w, err)
		return
	}
	d.writeData(w, result)
}

// changeSourceGroup rebinds a claimed account authorization source into
// another of the grantee's own enabled standard groups (§5.2 换绑段).
func (d *Deps) changeSourceGroup(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	var body struct {
		TargetGroupID *string `json:"targetGroupId"`
	}
	if !decodeStrictJSON(w, r, &body, map[string]bool{"targetGroupId": true}) {
		return
	}
	target := ""
	if body.TargetGroupID != nil {
		target = strings.TrimSpace(*body.TargetGroupID)
	}
	result, err := d.Store.ChangeSourceGroup(r.Context(), auth.SystemAccountID, r.PathValue("sourceId"), target, nowISO(d.Store))
	if err != nil {
		writeGovernanceError(r, w, err)
		return
	}
	d.writeData(w, result)
}

func (d *Deps) declineSource(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if err := d.Store.DeclineSource(r.Context(), auth.SystemAccountID, r.PathValue("sourceId"), nowISO(d.Store)); err != nil {
		writeGovernanceError(r, w, err)
		return
	}
	d.writeData(w, map[string]any{"status": StatusDeclined})
}

// pauseSource 服务接收方停用 POST /my-authorization-sources/{sourceId}/pause
// （runtime 级，§5.3）：无请求体、无管理面端点，仅接收方本人。
func (d *Deps) pauseSource(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	result, err := d.Store.PauseSource(r.Context(), auth.SystemAccountID, r.PathValue("sourceId"), nowISO(d.Store))
	if err != nil {
		writeGovernanceError(r, w, err)
		return
	}
	d.writeData(w, result)
}

// resumeSource 服务接收方启用 POST /my-authorization-sources/{sourceId}/resume
// （runtime 级，§5.3）：请求体可选 targetGroupId（账户授权无绑定时必填，
// 有绑定时 body 必须为空；分组授权忽略）。
func (d *Deps) resumeSource(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	input, ok := decodeResumeBody(w, r)
	if !ok {
		return
	}
	result, err := d.Store.ResumeSource(r.Context(), auth.SystemAccountID, r.PathValue("sourceId"), input.TargetGroupID, nowISO(d.Store))
	if err != nil {
		writeGovernanceError(r, w, err)
		return
	}
	d.writeData(w, result)
}

// 归还路由（POST /my-authorization-sources/{sourceId}/return）已随 revision 33
// 退役：接收方终止使用走接收方停用（§5.3），路由不挂载，内核按 404 应答。


func (d *Deps) pauseOffer(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if err := d.Store.SetOfferPaused(r.Context(), r.PathValue("id"), auth.SystemAccountID, true, false, nowISO(d.Store)); err != nil {
		writeGovernanceError(r, w, err)
		return
	}
	d.writeData(w, map[string]any{"status": StatusPaused})
}

// resumeOffer 服务 POST /my-authorizations/{id}/resume：请求体可选
// targetGroupId（§5.3——账户授权无绑定时必填，有绑定时 body 必须为空）。
func (d *Deps) resumeOffer(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	input, ok := decodeResumeBody(w, r)
	if !ok {
		return
	}
	if err := d.Store.ResumeOffer(r.Context(), r.PathValue("id"), auth.SystemAccountID, input, false, nowISO(d.Store)); err != nil {
		writeGovernanceError(r, w, err)
		return
	}
	d.writeData(w, map[string]any{"status": StatusActive})
}

// decodeResumeBody parses the optional {targetGroupId} body with the
// accept/change-group whitelist pattern（decodeStrictJSON 白名单模式）.
func decodeResumeBody(w http.ResponseWriter, r *http.Request) (ResumeInput, bool) {
	var body struct {
		TargetGroupID *string `json:"targetGroupId"`
	}
	if !decodeStrictJSON(w, r, &body, map[string]bool{"targetGroupId": true}) {
		return ResumeInput{}, false
	}
	input := ResumeInput{}
	if body.TargetGroupID != nil {
		input.TargetGroupID = strings.TrimSpace(*body.TargetGroupID)
	}
	return input, true
}

func (d *Deps) extendOffer(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	var body struct {
		ExpiresAt string `json:"expiresAt"`
	}
	if !decodeStrictJSON(w, r, &body, map[string]bool{"expiresAt": true}) {
		return
	}
	if err := d.Store.ExtendOffer(r.Context(), auth.SystemAccountID, r.PathValue("id"), ExtendInput{
		ExpiresAt: body.ExpiresAt,
	}, false, nowISO(d.Store)); err != nil {
		writeGovernanceError(r, w, err)
		return
	}
	d.writeData(w, map[string]any{"extended": true})
}

func (d *Deps) adminPauseOffer(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if err := d.Store.SetOfferPaused(r.Context(), r.PathValue("id"), auth.SystemAccountID, true, true, nowISO(d.Store)); err != nil {
		writeGovernanceError(r, w, err)
		return
	}
	d.writeData(w, map[string]any{"status": StatusPaused})
}

// adminResumeOffer 服务管理面 POST /authorizations/{id}/resume，与用户面
// resume 同构（可选 targetGroupId，§5.3）。
func (d *Deps) adminResumeOffer(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	input, ok := decodeResumeBody(w, r)
	if !ok {
		return
	}
	if err := d.Store.ResumeOffer(r.Context(), r.PathValue("id"), auth.SystemAccountID, input, true, nowISO(d.Store)); err != nil {
		writeGovernanceError(r, w, err)
		return
	}
	d.writeData(w, map[string]any{"status": StatusActive})
}

func (d *Deps) adminExtendOffer(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	var body struct {
		ExpiresAt string `json:"expiresAt"`
	}
	if !decodeStrictJSON(w, r, &body, map[string]bool{"expiresAt": true}) {
		return
	}
	if err := d.Store.ExtendOffer(r.Context(), auth.SystemAccountID, r.PathValue("id"), ExtendInput{
		ExpiresAt: body.ExpiresAt,
	}, true, nowISO(d.Store)); err != nil {
		writeGovernanceError(r, w, err)
		return
	}
	d.writeData(w, map[string]any{"extended": true})
}
