package authsys

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckauth"
)

// MountAuth registers the auth route family on the kernel
// (prefix /__aisys__/api/auth). Contract mirrors auth.routes.ts.
func (d *Deps) MountAuth(k *kernel.Kernel, cookieSameSite string, cookieSecure bool) {
	prefix := "/__aisys__/api/auth"
	k.RegisterFunc("GET "+prefix+"/captcha", d.getCaptcha)
	k.RegisterFunc("POST "+prefix+"/login", d.postLogin(cookieSameSite, cookieSecure))
	k.RegisterFunc("POST "+prefix+"/logout", d.postLogout(cookieSameSite, cookieSecure))
	// The auth family mirrors requireSessionContext (auth.routes.ts:396):
	// no global must_change_password gate, so a forced-password-change account
	// can still read /me and clear the flag via /change-password.
	k.Register("GET "+prefix+"/me", d.RequireSessionForAuthRoutes(false)(http.HandlerFunc(d.getMe)))
	k.Register("GET "+prefix+"/profile", d.RequireSessionForAuthRoutes(false)(http.HandlerFunc(d.getProfile)))
	k.Register("GET "+prefix+"/menu-visibility", d.RequireSessionForAuthRoutes(false)(http.HandlerFunc(d.getMenuVisibility)))
	k.Register("PATCH "+prefix+"/me", d.RequireSessionForAuthRoutes(true)(http.HandlerFunc(d.patchMe)))
	k.Register("PUT "+prefix+"/menu-visibility", d.RequireSessionForAuthRoutes(true)(http.HandlerFunc(d.putMenuVisibility)))
	k.Register("POST "+prefix+"/change-password", d.RequireSessionForAuthRoutes(true)(http.HandlerFunc(d.postChangePassword)))
	k.RegisterFunc("POST "+prefix+"/temporary-access-tokens", d.postTemporaryAccessToken)
	k.Register("POST "+prefix+"/temporary-access-tokens/revoke", d.RequireSessionForAuthRoutes(true)(http.HandlerFunc(d.postTemporaryAccessTokenRevoke)))
}

func (d *Deps) getCaptcha(w http.ResponseWriter, r *http.Request) {
	if d.CaptchaDisabled {
		kernel.WriteOK(w, map[string]any{"required": false}, "")
		return
	}
	result, err := d.Captcha.Issue(kernel.Context(r).ClientIP)
	if err != nil {
		kernel.WriteError(w, http.StatusInternalServerError, "验证码生成失败")
		return
	}
	if result.Blocked {
		if result.RetryAfter > 0 {
			w.Header().Set("Retry-After", itoaText(result.RetryAfter))
		}
		message := result.Message
		if message == "" {
			message = "验证码请求过于频繁，请稍后再试"
		}
		kernel.WriteError(w, http.StatusTooManyRequests, message)
		return
	}
	kernel.WriteOK(w, map[string]any{
		"required":  true,
		"captchaId": result.Challenge.CaptchaID,
		"image":     result.Challenge.Image,
		"expiresAt": result.Challenge.ExpiresAt.UTC().Format(time.RFC3339Nano),
	}, "")
}

func (d *Deps) postLogin(cookieSameSite string, cookieSecure bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Username    string  `json:"username"`
			Password    string  `json:"password"`
			CaptchaID   *string `json:"captchaId"`
			CaptchaCode *string `json:"captchaCode"`
		}
		if !kernel.DecodeJSON(w, r, &body) {
			return
		}
		if body.Username == "" || body.Password == "" {
			kernel.WriteBadRequest(w, "登录参数无效")
			return
		}
		if hasWhitespace(body.Username) || hasWhitespace(body.Password) {
			kernel.WriteBadRequest(w, "用户名和密码不能包含空格")
			return
		}
		if !d.CaptchaDisabled {
			if body.CaptchaID == nil || body.CaptchaCode == nil || *body.CaptchaID == "" || *body.CaptchaCode == "" {
				kernel.WriteBadRequest(w, "登录参数无效")
				return
			}
			verified, verifyErr := verifyCaptcha(d.Captcha, *body.CaptchaID, *body.CaptchaCode)
			// BUG-0171 K2 close-out (2026-10-23): a captcha state-store
			// failure is fail-closed — the handler answers 500 like the
			// Node login try/catch -> next(error) path and the D8
			// login-guard shape, never the 400 "wrong captcha" contract.
			if verifyErr != nil {
				kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", verifyErr)
				return
			}
			if !verified {
				kernel.WriteError(w, http.StatusBadRequest, "验证码错误或已过期")
				return
			}
		}
		clientIP := loginClientIP(r)
		// D8 (2026-09-20): a login-guard store failure is fail-closed — the
		// handler answers 500 like the Node next(error) path, never a silent
		// pass through the throttle.
		blocked, retryAfter, message, guardErr := d.LoginGuard.Check(clientIP, body.Username)
		if guardErr != nil {
			kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", guardErr)
			return
		}
		if blocked {
			setRetryAfter(w, retryAfter)
			kernel.WriteError(w, http.StatusTooManyRequests, message)
			return
		}
		verified, ok, err := d.Port.VerifyCredentials(r.Context(), body.Username, body.Password)
		if err != nil {
			kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
			return
		}
		if !ok {
			blocked, retryAfter, message, guardErr := d.LoginGuard.Failed(clientIP, body.Username)
			if guardErr != nil {
				// BUG-0248：此处 err 必为 nil（VerifyCredentials 错误分支已提前
				// return），根因必须传 guardErr，否则状态存储故障的 500 无因。
				kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", guardErr)
				return
			}
			if blocked {
				setRetryAfter(w, retryAfter)
				kernel.WriteError(w, http.StatusTooManyRequests, message)
				return
			}
			kernel.WriteError(w, http.StatusUnauthorized, "账号或密码错误")
			return
		}
		issued, issuedOK, err := d.Port.CreateSession(r.Context(), verified.SystemAccountID, verified.CredentialRevision, 14)
		if err != nil {
			kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
			return
		}
		if !issuedOK {
			blocked, retryAfter, message, guardErr := d.LoginGuard.Failed(clientIP, body.Username)
			if guardErr != nil {
				// BUG-0248：同上，CreateSession 的 err 为 nil，根因是 guardErr。
				kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", guardErr)
				return
			}
			if blocked {
				setRetryAfter(w, retryAfter)
				kernel.WriteError(w, http.StatusTooManyRequests, message)
				return
			}
			kernel.WriteError(w, http.StatusUnauthorized, "账号或密码已变更，请重新登录")
			return
		}
		d.LoginGuard.Success(clientIP, verified.Username)
		SetSessionCookie(w, issued.Token, cookieSameSite, cookieSecure, sessionMaxAge)
		kernel.WriteOK(w, CurrentUserSummary{
			ID: verified.SystemAccountID, Username: verified.Username, DisplayName: verified.DisplayName,
			Role: verified.Role, MustChangePassword: verified.MustChangePassword,
			Capabilities: d.capabilitiesOrEnabled(),
		}, "")
	}
}

func (d *Deps) postLogout(cookieSameSite string, cookieSecure bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookies := ParseCookie(r.Header.Get("Cookie"))
		if token := cookies[SessionCookieName]; token != "" {
			if err := d.Port.RevokeToken(r.Context(), token); err != nil {
				kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
				return
			}
		}
		ClearSessionCookie(w, cookieSameSite, cookieSecure)
		kernel.WriteOK(w, map[string]any{"loggedOut": true}, "")
	}
}

func (d *Deps) getMe(w http.ResponseWriter, r *http.Request) {
	auth := AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	kernel.WriteOK(w, d.currentUserSummary(auth), "")
}

func (d *Deps) getProfile(w http.ResponseWriter, r *http.Request) {
	auth := AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	summary, err := d.Accounts.FindByID(r.Context(), auth.SystemAccountID)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	summary.RequestLimits = normalizedProfileRequestLimitOverrides(summary.RequestLimits)
	effective, err := d.effectiveUserRequestLimits(r.Context(), summary.RequestLimits)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	aiAccountLimit, expeditedAccountLimit, err := d.effectiveAccountLimits(r.Context(), summary.AIAccountLimit, summary.ExpeditedAccountLimit)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	if summary.ID == "" {
		kernel.WriteError(w, http.StatusNotFound, "系统账户不存在")
		return
	}
	kernel.WriteOK(w, ProfileResponse{
		AccountSummary:                 summary,
		EffectiveRequestLimits:         effective,
		EffectiveAiAccountLimit:        aiAccountLimit,
		EffectiveExpeditedAccountLimit: expeditedAccountLimit,
	}, "")
}

func (d *Deps) patchMe(w http.ResponseWriter, r *http.Request) {
	auth := AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	if auth.MustChangePassword {
		writeMustChange(w)
		return
	}
	var body struct {
		DisplayName *string `json:"displayName"`
	}
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	if body.DisplayName == nil || *body.DisplayName == "" {
		kernel.WriteBadRequest(w, "用户资料参数无效")
		return
	}
	if hasWhitespace(*body.DisplayName) {
		kernel.WriteBadRequest(w, "显示名称不能包含空格")
		return
	}
	displayName := strings.TrimSpace(*body.DisplayName)
	before, err := d.Accounts.FindByID(r.Context(), auth.SystemAccountID)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	if before.ID == "" {
		kernel.WriteError(w, http.StatusNotFound, "系统账户不存在")
		return
	}
	if before.DisplayName == displayName {
		kernel.WriteOK(w, d.currentUserSummary(auth), "")
		return
	}
	_, err = d.Accounts.Patch(r.Context(), auth.SystemAccountID, PatchInput{
		ExpectedUpdatedAt: before.UpdatedAt,
		DisplayName:       &displayName,
	})
	if err != nil {
		var conflict *ConflictError
		if errors.As(err, &conflict) {
			kernel.WriteError(w, http.StatusConflict, conflict.Message)
			return
		}
		kernel.WriteError(w, http.StatusInternalServerError, "修改显示名称失败")
		return
	}
	updated, err := d.Accounts.FindByID(r.Context(), auth.SystemAccountID)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	d.recordOperationLog(r, OperationLogEntry{
		OperationScopeSystemAccountID: auth.SystemAccountID, Mode: "self",
		Module: "system_accounts", Action: "update", OperationKey: "auth.update_profile",
		ResourceType: "system_account", ResourceID: auth.SystemAccountID, ResourceName: updated.DisplayName,
		Summary: "修改显示名称：" + updated.DisplayName,
		Changes: []OperationLogChange{{Field: "displayName", Label: "显示名称", Before: before.DisplayName, After: updated.DisplayName}},
	})
	kernel.WriteOK(w, CurrentUserSummary{
		ID:                 updated.ID,
		Username:           updated.Username,
		DisplayName:        updated.DisplayName,
		Role:               updated.Role,
		MustChangePassword: updated.MustChangePassword,
		Capabilities:       d.capabilitiesOrEnabled(),
	}, "")
}

func (d *Deps) postChangePassword(w http.ResponseWriter, r *http.Request) {
	auth := AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var body struct {
		OldPassword *string `json:"oldPassword"`
		NewPassword *string `json:"newPassword"`
	}
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	if body.NewPassword == nil || len(*body.NewPassword) < 4 {
		kernel.WriteBadRequest(w, "密码参数无效")
		return
	}
	if hasWhitespace(*body.NewPassword) || (body.OldPassword != nil && hasWhitespace(*body.OldPassword)) {
		kernel.WriteBadRequest(w, "登录密码不能包含空格")
		return
	}
	// revision 是改密的凭据版本围栏：非首改分支来自在线旧密码校验结果，
	// 首改分支取自账户当前行；两者都交给 ChangePassword 在同一事务内复核。
	revision := ""
	if !auth.MustChangePassword {
		if body.OldPassword == nil || *body.OldPassword == "" {
			kernel.WriteBadRequest(w, "请填写当前密码")
			return
		}
		// DD2-E8 (2026-10-31): the non-mustChange face verifies the current
		// password online, so it shares the login-face LoginGuard budget
		// (Check -> VerifyCredentials -> Failed, same 10 failures / 10min
		// window and 15min lock): without it a hijacked session could
		// brute-force the current password unthrottled and persist a takeover
		// via the change itself. Guard shapes mirror postLogin byte for byte;
		// a guard store failure stays fail-closed (D8). The mustChange branch
		// below never consults the guard (first-time change is not penalized).
		clientIP := loginClientIP(r)
		blocked, retryAfter, message, guardErr := d.LoginGuard.Check(clientIP, auth.Username)
		if guardErr != nil {
			kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", guardErr)
			return
		}
		if blocked {
			setRetryAfter(w, retryAfter)
			kernel.WriteError(w, http.StatusTooManyRequests, message)
			return
		}
		verified, ok, err := d.Port.VerifyCredentials(r.Context(), auth.Username, *body.OldPassword)
		if err != nil {
			kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
			return
		}
		if !ok || verified.SystemAccountID != auth.SystemAccountID {
			blocked, retryAfter, message, guardErr := d.LoginGuard.Failed(clientIP, auth.Username)
			if guardErr != nil {
				// BUG-0248 镜像：VerifyCredentials 的 err 已提前 return，
				// 此处 500 的根因必为守卫存储故障，必须携带 guardErr。
				kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", guardErr)
				return
			}
			if blocked {
				setRetryAfter(w, retryAfter)
				kernel.WriteError(w, http.StatusTooManyRequests, message)
				return
			}
			kernel.WriteBadRequest(w, "当前密码不正确")
			return
		}
		d.LoginGuard.Success(clientIP, verified.Username)
		revision = verified.CredentialRevision
	} else {
		// 首改分支不校验旧密码，版本围栏必须取自账户当前行；读失败按改密
		// 失败处理，不带着空版本进入写事务。
		currentRevision, revisionErr := d.Port.CurrentCredentialRevision(r.Context(), auth.SystemAccountID)
		if revisionErr != nil {
			kernel.WriteError(w, http.StatusInternalServerError, "修改密码失败")
			return
		}
		revision = currentRevision
	}
	// 口令更新与其他会话吊销在 ChangePassword 的同一事务内完成（SEC-06）：
	// 两步分写会出现「新口令已生效但旧会话未吊销」或相反的中断态。
	changed, err := d.Port.ChangePassword(r.Context(), auth.SystemAccountID, revision, *body.NewPassword, auth.SessionID)
	if err != nil || !changed {
		kernel.WriteError(w, http.StatusInternalServerError, "修改密码失败")
		return
	}
	// DD2-E9 (2026-10-31): the self-service change now carries the same
	// operation-log footprint as patchMe / 操作日志设计.md「必须记录」的
	// change_password 动作：actor 由 recordOperationLog 从会话上下文回填，
	// 摘要与变更不携带任何密码值（Sensitive 标记照抄管理员 reset 路径）。
	d.recordOperationLog(r, OperationLogEntry{
		OperationScopeSystemAccountID: auth.SystemAccountID, Mode: "self",
		Module: "system_accounts", Action: "change_password", OperationKey: "auth.change_password",
		ResourceType: "system_account", ResourceID: auth.SystemAccountID, ResourceName: auth.DisplayName,
		Summary: "修改登录密码",
		Changes: []OperationLogChange{{Field: "password", Label: "登录密码", Before: "已设置", After: "已变更", Sensitive: true}},
	})
	kernel.WriteOK(w, CurrentUserSummary{
		ID: auth.SystemAccountID, Username: auth.Username, DisplayName: auth.DisplayName,
		Role: auth.Role, MustChangePassword: false,
		Capabilities: d.capabilitiesOrEnabled(),
	}, "")
}

func (d *Deps) postTemporaryAccessToken(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeTemporaryAccessTokenBody(w, r)
	if !ok {
		return
	}
	ttlSeconds := 900
	if len(body.TTLSeconds) > 0 {
		var value float64
		if string(body.TTLSeconds) == "null" || json.Unmarshal(body.TTLSeconds, &value) != nil || math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value {
			kernel.WriteBadRequest(w, "临时访问令牌参数无效")
			return
		}
		ttlSeconds = int(value)
	}
	if body.Username == "" || body.Password == "" || ttlSeconds < 60 || ttlSeconds > 3600 {
		kernel.WriteBadRequest(w, "临时访问令牌参数无效")
		return
	}
	if hasWhitespace(body.Username) || hasWhitespace(body.Password) {
		kernel.WriteBadRequest(w, "临时访问令牌参数无效")
		return
	}
	clientIP := loginClientIP(r)
	if !modelcheckauth.TemporaryAccessIPAllowed(clientIP, d.TemporaryAccessIPAllowlist) {
		kernel.WriteError(w, http.StatusForbidden, "当前来源不在临时访问令牌白名单中")
		return
	}
	blocked, retryAfter, message, guardErr := d.LoginGuard.Check(clientIP, body.Username)
	if guardErr != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", guardErr)
		return
	}
	if blocked {
		setRetryAfter(w, retryAfter)
		kernel.WriteError(w, http.StatusTooManyRequests, message)
		return
	}
	verified, ok, err := d.Port.VerifyCredentials(r.Context(), body.Username, body.Password)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	if !ok || !IsAdminRole(verified.Role) {
		// Node awaits recordFailedLoginAsync inside the same try block: a
		// store failure lands as 500 (D8 fail-closed), the block result stays
		// ignored exactly like auth.routes.ts.
		if _, _, _, failedErr := d.LoginGuard.Failed(clientIP, body.Username); failedErr != nil {
			// BUG-0248：VerifyCredentials 已成功（err 为 nil），根因是 failedErr。
			kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", failedErr)
			return
		}
		kernel.WriteError(w, http.StatusUnauthorized, "账号或密码错误")
		return
	}
	if verified.MustChangePassword {
		writeMustChange(w)
		return
	}
	temporary, temporaryOK, err := d.Port.CreateTemporaryToken(r.Context(), verified.SystemAccountID, verified.CredentialRevision, ttlSeconds)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	if !temporaryOK {
		kernel.WriteError(w, http.StatusUnauthorized, "账号或密码已变更，请重新申请")
		return
	}
	d.LoginGuard.Success(clientIP, verified.Username)
	d.recordOperationLog(r, OperationLogEntry{
		ActorSystemAccountID: verified.SystemAccountID, ActorUsername: verified.Username,
		ActorDisplayName: verified.DisplayName, ActorRole: verified.Role,
		OperationScopeSystemAccountID: verified.SystemAccountID, Mode: "self",
		Module: "auth", Action: "create", OperationKey: "auth.temporary_access_token.create",
		ResourceType: "system_session", ResourceID: temporary.SessionID, ResourceName: "temporary-access-token",
		Summary: "申请临时访问令牌，" + itoaText(ttlSeconds) + " 秒后过期",
	})
	w.Header().Set("Cache-Control", "no-store")
	kernel.WriteOK(w, map[string]any{
		"token":     temporary.Token,
		"tokenType": "Bearer",
		"expiresAt": temporary.ExpiresAt.UTC().Format(time.RFC3339Nano),
	}, "")
}

type temporaryAccessTokenBody struct {
	Username   string
	Password   string
	TTLSeconds json.RawMessage
}

func decodeTemporaryAccessTokenBody(w http.ResponseWriter, r *http.Request) (temporaryAccessTokenBody, bool) {
	var encoded json.RawMessage
	if !kernel.DecodeJSON(w, r, &encoded) {
		return temporaryAccessTokenBody{}, false
	}
	var raw map[string]json.RawMessage
	if len(encoded) == 0 || json.Unmarshal(encoded, &raw) != nil || raw == nil {
		kernel.WriteBadRequest(w, "临时访问令牌参数无效")
		return temporaryAccessTokenBody{}, false
	}
	for key := range raw {
		switch key {
		case "username", "password", "ttlSeconds":
		default:
			kernel.WriteBadRequest(w, "临时访问令牌参数无效")
			return temporaryAccessTokenBody{}, false
		}
	}
	body := temporaryAccessTokenBody{}
	if value, exists := raw["username"]; exists {
		if err := json.Unmarshal(value, &body.Username); err != nil {
			kernel.WriteBadRequest(w, "临时访问令牌参数无效")
			return temporaryAccessTokenBody{}, false
		}
	}
	if value, exists := raw["password"]; exists {
		if err := json.Unmarshal(value, &body.Password); err != nil {
			kernel.WriteBadRequest(w, "临时访问令牌参数无效")
			return temporaryAccessTokenBody{}, false
		}
	}
	if value, exists := raw["ttlSeconds"]; exists {
		body.TTLSeconds = value
	}
	return body, true
}

func (d *Deps) postTemporaryAccessTokenRevoke(w http.ResponseWriter, r *http.Request) {
	cookies := ParseCookie(r.Header.Get("Cookie"))
	kind, token, temporary := ResolveSystemAccessToken(r.Header.Get("Authorization"), cookies[SessionCookieName])
	if kind != "token" || !temporary {
		kernel.WriteBadRequest(w, "只能撤销当前临时访问令牌")
		return
	}
	auth := AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	d.recordOperationLog(r, OperationLogEntry{
		OperationScopeSystemAccountID: auth.SystemAccountID, Mode: "self",
		Module: "auth", Action: "delete", OperationKey: "auth.temporary_access_token.revoke",
		ResourceType: "system_session", ResourceID: auth.SessionID, ResourceName: "temporary-access-token",
		Summary: "撤销当前临时访问令牌",
	})
	if err := d.Port.RevokeToken(r.Context(), token); err != nil {
		kernel.WriteError(w, http.StatusInternalServerError, "撤销临时访问令牌失败")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	kernel.WriteOK(w, map[string]any{"revoked": true}, "")
}

func writeMustChange(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(`{"message":"请先修改初始密码","code":"must_change_password"}`))
}

func setRetryAfter(w http.ResponseWriter, seconds int) {
	if seconds > 0 {
		w.Header().Set("Retry-After", itoaText(seconds))
	}
}

func loginClientIP(r *http.Request) string {
	ip := kernel.Context(r).ClientIP
	if ip == "" {
		return "unknown"
	}
	return ip
}

func itoaText(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}

func boolPtr(value bool) *bool { return &value }

var _ = modelcheckauth.ErrSessionExpired
