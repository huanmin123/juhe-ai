package authsys

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	businesssettings "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/settings"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/businessauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckauth"
)

const (
	SessionCookieName = "juhe_ai_session"
	sessionMaxAge     = 14 * 24 * time.Hour
)

var temporaryTokenPattern = regexp.MustCompile(`^juhe_tmp_[A-Za-z0-9_-]{43}$`)
var bearerPattern = regexp.MustCompile(`(?i)^Bearer\s+(.+)$`)

// ResolveSystemAccessToken mirrors temporary-access-token.ts: Authorization
// takes absolute precedence; absence of both yields none.
func ResolveSystemAccessToken(authorization, cookieToken string) (kind string, token string, temporary bool) {
	if authorization != "" {
		trimmed := strings.TrimSpace(authorization)
		match := bearerPattern.FindStringSubmatch(trimmed)
		if match == nil {
			return "invalid", "", false
		}
		candidate := match[1]
		if !temporaryTokenPattern.MatchString(candidate) {
			return "invalid", "", false
		}
		return "token", candidate, true
	}
	if cookieToken == "" {
		return "none", "", false
	}
	return "token", cookieToken, false
}

// ParseCookie mirrors parseCookie from auth.routes.ts.
func ParseCookie(cookieHeader string) map[string]string {
	result := map[string]string{}
	for _, part := range strings.Split(cookieHeader, ";") {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		pieces := strings.SplitN(trimmed, "=", 2)
		if len(pieces) != 2 || pieces[0] == "" {
			continue
		}
		result[pieces[0]] = pieces[1]
	}
	return result
}

func secretHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

type authContextKey struct{}

// SystemSettingReader is the narrow settings boundary needed by profile and
// the self-service menu visibility preference. It keeps auth HTTP tests
// independent from a concrete settings store.
type SystemSettingReader interface {
	GetSystem(context.Context, string, string) (businesssettings.Setting, bool, error)
	PutSystem(context.Context, string, string, string, string) (businesssettings.Setting, error)
}

// AuthContext mirrors RequestAuthContext.
type AuthContext struct {
	SystemAccountID    string
	Username           string
	DisplayName        string
	Role               string
	MustChangePassword bool
	SessionID          string
}

func WithAuthContext(ctx context.Context, auth *AuthContext) context.Context {
	return context.WithValue(ctx, authContextKey{}, auth)
}

// AuthContextFrom extracts the authenticated actor, if any.
func AuthContextFrom(r *http.Request) *AuthContext {
	if value, ok := r.Context().Value(authContextKey{}).(*AuthContext); ok {
		return value
	}
	return nil
}

// CaptchaIssuer is the captcha surface the auth routes consume
// (Issue/Verify). *modelcheckauth.CaptchaService is the process-local memory
// driver; SharedCaptchaService is the Redis runtime-state driver
// (BUG-0171.4). The Verify face is error-free because the memory driver's
// process-local store never fails; drivers whose verify can hit a state-store
// error additionally implement CaptchaErrorVerifier.
type CaptchaIssuer interface {
	Issue(clientIP string) (modelcheckauth.CaptchaIssueResult, error)
	Verify(captchaID, code string) bool
}

// CaptchaErrorVerifier is the optional fail-closed verify surface (BUG-0171
// K2 close-out, 2026-10-23): drivers whose Verify consumes a state store
// implement it, and postLogin maps a non-nil error to 500 like the Node
// login try/catch -> next(error) path and the D8 login-guard verdict. The
// memory driver keeps satisfying only CaptchaIssuer; verifyCaptcha falls
// back to its error-free Verify when this face is absent.
type CaptchaErrorVerifier interface {
	VerifyWithError(captchaID, code string) (bool, error)
}

// verifyCaptcha runs the login captcha check through the error-carrying
// VerifyWithError face when the driver provides one (Redis runtime-state
// driver) and falls back to the error-free CaptchaIssuer.Verify otherwise
// (the process-local memory driver, whose store never fails). A non-nil
// error is fail-closed: postLogin answers 500 instead of reading it as a
// wrong code.
func verifyCaptcha(captcha CaptchaIssuer, captchaID, code string) (bool, error) {
	if verifier, ok := captcha.(CaptchaErrorVerifier); ok {
		return verifier.VerifyWithError(captchaID, code)
	}
	return captcha.Verify(captchaID, code), nil
}

// LoginGuardDriver is the login-throttle surface the auth routes consume.
// *modelcheckauth.LoginGuard is the process-local memory driver (never
// fails); SharedLoginGuard is the Redis runtime-state driver (BUG-0171.4).
//
// D8 verdict (2026-09-20): the login lock is fail-closed. The Redis driver
// propagates state-store failures from Check/Failed and the login handlers
// map them to 500, mirroring the Node async paths where
// checkLoginAllowedAsync / recordFailedLoginAsync reject on a store failure
// and land as next(error) -> 500. A state Redis outage must never read as
// "not locked".
type LoginGuardDriver interface {
	Check(ip, username string) (blocked bool, retryAfter int, message string, err error)
	Failed(ip, username string) (blocked bool, retryAfter int, message string, err error)
	Success(ip, username string)
}

// Deps bundles the K2 collaborators.
type Deps struct {
	Port       businessauth.Port
	Accounts   *AccountStore
	Settings   SystemSettingReader
	Captcha    CaptchaIssuer
	LoginGuard LoginGuardDriver
	// TemporaryAccessIPAllowlist is the parsed, exact source-IP allowlist for
	// POST /auth/temporary-access-tokens. An empty list denies every source.
	TemporaryAccessIPAllowlist []string
	Now                        func() time.Time
	CaptchaDisabled            bool
	DevAutoLoginUsername       string
	Sink                       OperationLogSink
	// AuthenticatedRateLimit mirrors app.use(systemApiPrefix,
	// systemApiAuthenticatedRateLimit): applied right after the session is
	// resolved (requireAuth -> user rate limit order, Node
	// system-api-app.ts lines 155-158). It returns false after writing the
	// 429 contract. Nil disables the user rate limit; the composition root
	// wires the shared limiter.
	AuthenticatedRateLimit func(w http.ResponseWriter, r *http.Request, systemAccountID string) bool
	// Capabilities 是部署级能力位来源（与用户权限正交，同一部署内所有登录
	// 用户读到同一组值）。nil 按「审计开启」处理，避免包内测试与旧装配默认翻转。
	Capabilities func() Capabilities
}

// Capabilities is the deployment-level capability set exposed in the session
// summary so the SPA can trim menus and routes without a second bootstrap
// request (2026-11-09: audit logs become switchable per deployment).
type Capabilities struct {
	AuditLogs bool `json:"auditLogs"`
}

// rateLimitOrWrite applies the optional user rate limit once the actor is
// known; a nil hook keeps the per-package tests self-contained.
func (d *Deps) rateLimitOrWrite(w http.ResponseWriter, r *http.Request, systemAccountID string) bool {
	if d.AuthenticatedRateLimit == nil {
		return true
	}
	return d.AuthenticatedRateLimit(w, r, systemAccountID)
}

// RequireSession mirrors requireAuth (auth.middleware.ts:12-64): token
// resolution, dev auto login when no token, session lookup, touch on
// side-effect requests, and the global must_change_password 403 gate
// (auth.middleware.ts:51-54, D-214): every route family behind requireAuth
// rejects an account that must change its initial password before it can
// reach any handler.
func (d *Deps) RequireSession(touch bool) func(http.Handler) http.Handler {
	return d.sessionMiddleware(touch, true)
}

// RequireSessionForAuthRoutes mirrors requireSessionContext
// (auth.routes.ts:396): the auth route family itself stays reachable for a
// must_change_password account so it can read its own flag (GET /auth/me) and
// clear it (POST /auth/change-password); only PATCH /auth/me gates itself
// (auth.routes.ts:283-286). There is no global gate here, exactly like Node.
func (d *Deps) RequireSessionForAuthRoutes(touch bool) func(http.Handler) http.Handler {
	return d.sessionMiddleware(touch, false)
}

func (d *Deps) sessionMiddleware(touch, gateMustChangePassword bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cookies := ParseCookie(r.Header.Get("Cookie"))
			kind, token, _ := ResolveSystemAccessToken(r.Header.Get("Authorization"), cookies[SessionCookieName])
			switch kind {
			case "invalid":
				kernel.WriteError(w, http.StatusUnauthorized, "访问令牌无效或已过期")
				return
			case "none":
				if auth := d.developmentAutoLogin(); auth != nil {
					if !d.rateLimitOrWrite(w, r, auth.SystemAccountID) {
						return
					}
					next.ServeHTTP(w, r.WithContext(WithAuthContext(r.Context(), auth)))
					return
				}
				// D-216: with a configured dev auto-login username the Node
				// developmentAutoLoginContextAsync throws when the account is
				// missing or inactive (development-auto-login.ts), which lands
				// as a 500 through next(error) — a server misconfiguration,
				// not an anonymous request. Only the unconfigured case falls
				// through to the 401 contract.
				if d.DevAutoLoginUsername != "" {
					kernel.WriteError(w, http.StatusInternalServerError, "服务器内部错误")
					return
				}
				kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
				return
			}
			actor, err := d.Port.Authenticate(r.Context(), token, false, touch)
			if err != nil {
				if errors.Is(err, modelcheckauth.ErrSessionExpired) {
					kernel.WriteError(w, http.StatusUnauthorized, "登录会话已过期")
					return
				}
				kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
				return
			}
			// Node checks mustChangePassword inside requireAuth after the
			// session resolution and touch but before the user rate limit
			// (auth.middleware.ts:51-54 precede the system-api-app rate
			// limiter), so the gate sits before rateLimitOrWrite here too.
			if gateMustChangePassword && actor.MustChangePassword {
				writeMustChange(w)
				return
			}
			if !d.rateLimitOrWrite(w, r, actor.SystemAccountID) {
				return
			}
			auth := &AuthContext{
				SystemAccountID:    actor.SystemAccountID,
				Username:           actor.Username,
				DisplayName:        actor.DisplayName,
				Role:               actor.Role,
				MustChangePassword: actor.MustChangePassword,
				SessionID:          actor.SessionID,
			}
			next.ServeHTTP(w, r.WithContext(WithAuthContext(r.Context(), auth)))
		})
	}
}

// RequireAdmin mirrors requireAdmin.
func (d *Deps) RequireAdmin(next http.Handler) http.Handler {
	return d.RequireSession(true)(requireRole("admin", "需要管理员权限")(next))
}

// RequireSuperAdmin mirrors requireSuperAdmin.
func (d *Deps) RequireSuperAdmin(next http.Handler) http.Handler {
	return d.RequireSession(true)(requireRole("super_admin", "需要超级管理员权限")(next))
}

func requireRole(allowedRole, message string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auth := AuthContextFrom(r)
			if auth == nil {
				kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
				return
			}
			ok := auth.Role == allowedRole || (allowedRole == "admin" && auth.Role == "super_admin")
			if !ok {
				kernel.WriteError(w, http.StatusForbidden, message)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (d *Deps) developmentAutoLogin() *AuthContext {
	if d.DevAutoLoginUsername == "" {
		return nil
	}
	summary, err := d.Accounts.FindByUsername(context.Background(), d.DevAutoLoginUsername)
	if err != nil || summary.ID == "" || summary.Status != "active" {
		return nil
	}
	return &AuthContext{
		SystemAccountID:    summary.ID,
		Username:           summary.Username,
		DisplayName:        summary.DisplayName,
		Role:               summary.Role,
		MustChangePassword: false,
		SessionID:          "development-auto-login",
	}
}

// SetSessionCookie writes the session cookie with the Node contract
// (HttpOnly, Path=/, SameSite from config, MaxAge 14 days).
func SetSessionCookie(w http.ResponseWriter, token string, sameSite string, secure bool, maxAge time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(maxAge / time.Second),
		HttpOnly: true,
		SameSite: sameSiteMode(sameSite),
		Secure:   secure,
	})
}

func ClearSessionCookie(w http.ResponseWriter, sameSite string, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
		SameSite: sameSiteMode(sameSite), Secure: secure,
	})
}

func sameSiteMode(value string) http.SameSite {
	switch strings.ToLower(value) {
	case "strict":
		return http.SameSiteStrictMode
	case "none":
		return http.SameSiteNoneMode
	default:
		return http.SameSiteLaxMode
	}
}

// CurrentUserSummary mirrors currentUserSummary.
type CurrentUserSummary struct {
	ID                 string       `json:"id"`
	Username           string       `json:"username"`
	DisplayName        string       `json:"displayName"`
	Role               string       `json:"role"`
	MustChangePassword bool         `json:"mustChangePassword"`
	Capabilities       Capabilities `json:"capabilities"`
}

// capabilitiesOrEnabled returns the deployment capabilities; a nil source
// (package tests / legacy assemblies) keeps audit logs enabled.
func (d *Deps) capabilitiesOrEnabled() Capabilities {
	if d == nil || d.Capabilities == nil {
		return Capabilities{AuditLogs: true}
	}
	return d.Capabilities()
}

func (d *Deps) currentUserSummary(auth *AuthContext) CurrentUserSummary {
	return CurrentUserSummary{
		ID: auth.SystemAccountID, Username: auth.Username, DisplayName: auth.DisplayName,
		Role: auth.Role, MustChangePassword: auth.MustChangePassword,
		Capabilities: d.capabilitiesOrEnabled(),
	}
}
