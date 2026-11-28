// Package uibootstrap ports the ui-bootstrap route family (Node
// backend/src/modules/ui-bootstrap/ui-bootstrap.routes.ts +
// storage/user-reference-data.repository.ts): the per-user reference data
// options (owner-level default group and route strategies) mounted on
// both the admin /ui-bootstrap prefix and the forceSelfAccessScope
// /my-ui-bootstrap prefix.
package uibootstrap

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// Deps bundles the ui-bootstrap collaborators.
type Deps struct {
	DB   *sql.DB
	Auth *authsys.Deps
}

// Mount wires the ui-bootstrap surfaces:
//
//	GET /__aisys__/api/ui-bootstrap/options       (requireAdmin)
//	GET /__aisys__/api/my-ui-bootstrap/options    (forceSelfAccessScope)
func (d *Deps) Mount(k *kernel.Kernel) {
	prefix := "/__aisys__/api"
	k.Register("GET "+prefix+"/ui-bootstrap/options", d.Auth.RequireAdmin(http.HandlerFunc(d.options(false))))
	k.Register("GET "+prefix+"/my-ui-bootstrap/options", d.Auth.RequireSession(true)(http.HandlerFunc(d.options(true))))
}

func (d *Deps) options(selfOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// parseRequestScopeQuery: an explicit blank systemAccountId query
		// value is a 400.
		if values := r.URL.Query()["systemAccountId"]; len(values) > 0 && strings.TrimSpace(values[0]) == "" {
			kernel.WriteBadRequest(w, "系统账号 ID 不能为空")
			return
		}
		scope := requestScope(r)
		if selfOnly {
			scope = selfScope(r)
		}
		// Admin callers without a target scope are rejected (Node
		// ui-bootstrap.routes.ts): 请选择目标系统账户.
		if scope.IsAdmin && scope.FilterID == "" {
			kernel.WriteBadRequest(w, "请选择目标系统账户")
			return
		}
		systemAccountID := scope.scopedID()
		if systemAccountID == "" {
			systemAccountID = scope.ViewerID
		}
		reference, err := d.findUserReferenceData(r.Context(), systemAccountID)
		if err != nil {
			kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
			return
		}
		if reference == nil {
			kernel.WriteNotFound(w, "系统账户不存在")
			return
		}
		kernel.WriteOK(w, reference, "")
	}
}

type accessScope struct {
	ViewerID string
	IsAdmin  bool
	FilterID string
}

func (a accessScope) scopedID() string {
	if !a.IsAdmin {
		return a.ViewerID
	}
	return strings.TrimSpace(a.FilterID)
}

// requestScope mirrors getRequestAccessScope(query.systemAccountId).
func requestScope(r *http.Request) accessScope {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		return accessScope{}
	}
	if auth.Role != "admin" && auth.Role != "super_admin" {
		return accessScope{ViewerID: auth.SystemAccountID}
	}
	filter := strings.TrimSpace(r.URL.Query().Get("systemAccountId"))
	if filter == "all" {
		filter = ""
	}
	return accessScope{ViewerID: auth.SystemAccountID, IsAdmin: true, FilterID: filter}
}

// selfScope mirrors forceSelfAccessScope.
func selfScope(r *http.Request) accessScope {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		return accessScope{}
	}
	return accessScope{ViewerID: auth.SystemAccountID}
}

// userReferenceData mirrors UserReferenceData（T260 收敛：分组归属是 owner 级
// 单一资源，响应为 vendor 无关的 defaultGroup，无 providerCode 维度）。
type userReferenceData struct {
	SystemAccountID               string                   `json:"systemAccountId"`
	DefaultGroup                  *groupRef                `json:"defaultGroup,omitempty"`
	DefaultRouteStrategy          *defaultRouteStrategyRef `json:"defaultRouteStrategy,omitempty"`
	PreferredDefaultRouteStrategy *defaultRouteStrategyRef `json:"preferredDefaultRouteStrategy,omitempty"`
}

type groupRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type defaultRouteStrategyRef struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Mode   string `json:"mode"`
	Status string `json:"status"`
}

func (d *Deps) table(name string) string {
	return "juhe_business." + name
}

// bind 把 `?` 占位符改写为 PG 的 $n（ISSUE-005 同类）：本包查询按 Node
// 语义使用 `?`，直达 pgx 会触发 42601 语法错误（2026-09-25 生产
// my-ui-bootstrap 500，failureReason 定位）。
func (d *Deps) bind(query string) string {
	var out strings.Builder
	index := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			out.WriteString("$" + strconv.Itoa(index))
			index++
		} else {
			out.WriteByte(query[i])
		}
	}
	return out.String()
}

// findUserReferenceData mirrors findUserReferenceDataForSystemAccountAsync.
func (d *Deps) findUserReferenceData(ctx context.Context, systemAccountID string) (*userReferenceData, error) {
	owner := strings.TrimSpace(systemAccountID)
	if owner == "" {
		return nil, nil
	}
	// 供应商解耦后组无 provider 维度（设计 §8）：每 owner 至多一个启用默认组，
	// 查询不读 provider 列；响应按 vendor 无关的单一 defaultGroup 投影
	// （T260 收敛：原 providerCode 维度已退役）。
	query := `
		SELECT
			system_accounts.id AS system_account_id,
			groups.id AS group_id,
			groups.name AS group_name,
			groups.enabled AS group_enabled,
			default_routes.route_strategy_id,
			default_routes.route_strategy_name,
			default_routes.route_strategy_mode,
			default_routes.route_strategy_status,
			default_routes.route_binding_status
		FROM ` + d.table("system_accounts") + ` system_accounts
		LEFT JOIN ` + d.table("groups") + ` groups
			ON groups.system_account_id = system_accounts.id
			AND groups.is_default = 1
		LEFT JOIN (
			SELECT
				route_strategy_groups.system_account_id,
				route_strategy_groups.group_id,
				route_strategy_groups.status AS route_binding_status,
				route_strategies.id AS route_strategy_id,
				route_strategies.name AS route_strategy_name,
				route_strategies.mode AS route_strategy_mode,
				route_strategies.status AS route_strategy_status,
				route_strategies.created_at AS route_strategy_created_at
			FROM ` + d.table("route_strategy_groups") + ` route_strategy_groups
			INNER JOIN ` + d.table("route_strategies") + ` route_strategies
				ON route_strategies.id = route_strategy_groups.route_strategy_id
				AND route_strategies.system_account_id = route_strategy_groups.system_account_id
				AND route_strategies.is_default = 1
		) default_routes
			ON default_routes.system_account_id = groups.system_account_id
			AND default_routes.group_id = groups.id
		WHERE system_accounts.id = ?
		ORDER BY
			CASE WHEN default_routes.route_binding_status = 'active' THEN 0 ELSE 1 END ASC,
			CASE WHEN default_routes.route_strategy_status = 'active' THEN 0 ELSE 1 END ASC,
			default_routes.route_strategy_created_at ASC,
			default_routes.route_strategy_id ASC`
	rows, err := d.DB.QueryContext(ctx, d.bind(query), owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reference := &userReferenceData{SystemAccountID: owner}
	sawRow := false
	for rows.Next() {
		sawRow = true
		var (
			systemAccountID string
			groupID         sql.NullString
			groupName       sql.NullString
			groupEnabled    sql.NullBool
			strategyID      sql.NullString
			strategyName    sql.NullString
			strategyMode    sql.NullString
			strategyStatus  sql.NullString
			bindingStatus   sql.NullString
		)
		if err := rows.Scan(&systemAccountID, &groupID, &groupName, &groupEnabled,
			&strategyID, &strategyName, &strategyMode, &strategyStatus, &bindingStatus); err != nil {
			return nil, err
		}
		// owner 的唯一默认组直接投影（组不存在时 LEFT JOIN 给出 NULL 行，跳过）。
		id := strings.TrimSpace(groupID.String)
		name := strings.TrimSpace(groupName.String)
		if id == "" || name == "" {
			continue
		}
		if reference.DefaultGroup == nil {
			reference.DefaultGroup = &groupRef{ID: id, Name: name}
		}
		if strategy := routeStrategyRef(strategyID, strategyName, strategyMode, strategyStatus); strategy != nil && reference.DefaultRouteStrategy == nil {
			reference.DefaultRouteStrategy = strategy
		}
		if reference.PreferredDefaultRouteStrategy == nil &&
			groupEnabled.Valid && groupEnabled.Bool &&
			bindingStatus.String == "active" {
			if strategy := routeStrategyRef(strategyID, strategyName, strategyMode, strategyStatus); strategy != nil && strategy.Status == "active" {
				reference.PreferredDefaultRouteStrategy = strategy
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !sawRow {
		return nil, nil
	}
	return reference, nil
}

// routeStrategyRef mirrors routeStrategyReferenceFromRow.
func routeStrategyRef(id, name, mode, status sql.NullString) *defaultRouteStrategyRef {
	idText := strings.TrimSpace(id.String)
	nameText := strings.TrimSpace(name.String)
	if idText == "" || nameText == "" || !mode.Valid || mode.String == "" || !status.Valid || status.String == "" {
		return nil
	}
	return &defaultRouteStrategyRef{ID: idText, Name: nameText, Mode: mode.String, Status: status.String}
}
