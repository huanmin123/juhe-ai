package statreads

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// GLOBALStats* mirror usage-stats-types.ts GLOBAL_STATS_SYSTEM_ACCOUNT_ID /
// GLOBAL_STATS_SCOPE_ID.
const (
	globalStatsSystemAccountID = "global"
	globalStatsScopeID         = "global"
)

// Deps bundles the statreads collaborators. Business reaches the business
// database (accounts / system_accounts / groups ...), Stats reaches the stats
// database (usage_stats_* / *_windows / account_health_hourly ...) — both
// alias the shared pool handle with juhe_business.*/juhe_stats.* schema
// qualification.
type Deps struct {
	Business DB
	Stats    DB
	Auth     *authsys.Deps
	Now      func() time.Time
	Timezone TimezoneSource
	// RuntimeMode mirrors runtimeConfig.runtimeMode ('standalone' |
	// 'performance'); empty keeps the standalone contract.
	RuntimeMode string
	// ObserveDuration 记录统计读面端点耗时；endpoint 由 statReadEndpointLabel
	// 收敛为有界标签。nil 时跳过指标记录（测试与未接指标的嵌入式用法）。
	ObserveDuration func(endpoint string, duration time.Duration)
}

// observeStatRead 包一层端点级耗时直方图；权限拒绝、参数错误也计入，
// 因为它们同样占用统计读面延迟。
func (d *Deps) observeStatRead(next http.Handler) http.Handler {
	if d.ObserveDuration == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startedAt := time.Now()
		next.ServeHTTP(w, r)
		d.ObserveDuration(statReadEndpointLabel(r.URL.Path), time.Since(startedAt))
	})
}

// Mount wires the statreads route families:
//
//	GET /__aisys__/api/stats/*            (requireAdmin)
//	GET /__aisys__/api/my-stats/*         (forceSelfAccessScope; the
//	  router-internal requireAdmin routes stay 403 here, mirroring the Node
//	  role downgrade)
//	GET /__aisys__/api/usage-records      (requireAdmin)
//	GET /__aisys__/api/my-usage-records   (forceSelfAccessScope)
func (d *Deps) Mount(k *kernel.Kernel) {
	prefix := "/__aisys__/api"
	admin := d.Auth.RequireAdmin
	self := d.selfScopeSession()
	register := func(pattern string, handler http.Handler) {
		k.Register(pattern, d.observeStatRead(handler))
	}

	// stats family surfaces: {prefix} resolves to /stats (admin scope) and
	// /my-stats (self scope).
	for _, surface := range []struct {
		base string
		wrap func(http.Handler) http.Handler
		self bool
	}{
		{prefix + "/stats", admin, false},
		{prefix + "/my-stats", self, true},
	} {
		base := surface.base
		selfOnly := surface.self
		overview := surface.wrap(http.HandlerFunc(d.overviewSectionHandler(selfOnly)))
		register("GET "+base+"/usage-overview/summary", overview)
		register("GET "+base+"/usage-overview/daily-trend", overview)
		register("GET "+base+"/usage-overview/hourly-trend", overview)
		register("GET "+base+"/usage-overview/model-distribution", overview)
		register("GET "+base+"/usage-overview/errors", overview)
		register("GET "+base+"/usage-window", surface.wrap(http.HandlerFunc(d.usageWindowHandler)))
		register("GET "+base+"/ai-performance", surface.wrap(http.HandlerFunc(d.aiPerformanceBaseHandler(selfOnly))))
		register("GET "+base+"/ai-performance/series", surface.wrap(http.HandlerFunc(d.aiPerformanceSeriesHandler(selfOnly))))
		register("GET "+base+"/ai-performance/accounts", surface.wrap(http.HandlerFunc(d.aiPerformanceAccountsHandler(selfOnly))))
		register("GET "+base+"/ai-health", surface.wrap(http.HandlerFunc(d.aiHealthListHandler(selfOnly))))
		register("GET "+base+"/ai-health/hour-detail", surface.wrap(http.HandlerFunc(d.aiHealthHourDetailHandler(selfOnly))))
		register("GET "+base+"/account-usage", surface.wrap(http.HandlerFunc(d.accountUsageHandler(selfOnly))))
		register("GET "+base+"/account-usage/options", surface.wrap(http.HandlerFunc(d.accountUsageOptionsHandler(selfOnly))))
		register("GET "+base+"/account-usage/summary", surface.wrap(http.HandlerFunc(d.accountUsageSummaryHandler(selfOnly))))
		register("GET "+base+"/account-usage/trend", surface.wrap(http.HandlerFunc(d.accountUsageTrendHandler(selfOnly))))
	}

	register("GET "+prefix+"/usage-records", admin(http.HandlerFunc(d.usageRecordsListHandler(false))))
	register("GET "+prefix+"/my-usage-records", self(http.HandlerFunc(d.usageRecordsListHandler(true))))
}

// selfScopeSession mirrors requireSession + forceSelfAccessScope: after the
// session resolves, the auth context re-enters with the role downgraded to
// "user", so router-internal requireAdmin routes answer 403 on the my-*
// surfaces exactly like Node.
func (d *Deps) selfScopeSession() func(http.Handler) http.Handler {
	// Package tests inject the auth context directly without an authsys Deps.
	if d.Auth == nil {
		return downgradeRole
	}
	session := d.Auth.RequireSession(true)
	return func(next http.Handler) http.Handler {
		return session(downgradeRole(next))
	}
}

// downgradeRole re-enters the auth context with the role pinned to "user"
// (forceSelfAccessScope's ALS write).
func downgradeRole(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth := authsys.AuthContextFrom(r); auth != nil {
			downgraded := *auth
			downgraded.Role = "user"
			next.ServeHTTP(w, r.WithContext(authsys.WithAuthContext(r.Context(), &downgraded)))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// timezoneLocation resolves the configured usageStatsTimezone into a
// *time.Location (Node usageStatsTimezoneAsync + time.LoadLocation).
func (d *Deps) timezoneLocation(ctx context.Context) (*time.Location, error) {
	name, err := d.Timezone(ctx)
	if err != nil {
		return nil, err
	}
	return time.LoadLocation(name)
}

// statReadsMissingIdentityMessage 是 fail-closed 门（T93-8 / C1-C18）的对外文案。
const statReadsMissingIdentityMessage = "缺少系统账户身份，无法读取统计数据"

// requireReadScope 解析读面作用域并执行 fail-closed 判定：非管理员且 scopedID
// 为空（认证上下文没有 SystemAccountID）时直接 403，返回 ok=false 且已写响应。
// 读面 SQL 的租户条件缺省会退化成全租户全量读，因此不得把「空作用域」当作
// 「全站可见」——管理员空过滤由 canAccessAll 单独放行（全站视图语义不变）。
func (d *Deps) requireReadScope(w http.ResponseWriter, r *http.Request, selfOnly bool) (AccessScope, bool) {
	scope := requestScope(r)
	if selfOnly {
		scope = selfScope(r)
	}
	if scope.incompleteScope() {
		kernel.WriteError(w, http.StatusForbidden, statReadsMissingIdentityMessage)
		return AccessScope{}, false
	}
	return scope, true
}

func nullStringPtr(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	return &value.String
}
